package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	combatLogPoll               = 400 * time.Millisecond
	combatLogLineLimit          = 64 << 10
	combatLogHeaderProbe        = 8 << 10
	combatLogTailHeaderProbe    = 4 << 20
	combatLogHeadBytes          = 64
	combatLogTailWindow         = 500 * time.Millisecond
	combatLogMaxTailLines       = 512
	combatLogInactivityTimeout  = 120 * time.Second
	combatLogNulGrace           = 2 * time.Second
	combatLogMinLines           = 15
	combatLogMaxRawBytes        = 60 << 20
	combatLogMaxGzBytes         = 5 << 20
	combatLogMaxQueue           = 25
	combatLogMaxQueueBytes      = 50 << 20
	combatLogDrainTimeout       = 15 * time.Second
	combatLogDirMeasureInterval = 10 * time.Minute
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

type syncedCombatLogSummary struct {
	ID          string  `json:"id"`
	URL         string  `json:"url"`
	BossName    string  `json:"bossName"`
	ZoneName    string  `json:"zoneName,omitempty"`
	Kill        *bool   `json:"kill,omitempty"`
	DurationSec float64 `json:"durationSec"`
	PlayerCount int     `json:"playerCount"`
	UploadedAt  int64   `json:"uploadedAt"`
}

type combatPull struct {
	fileName string
	raw      []byte
}

type queuedCombatPull struct {
	id       uint64
	fileName string
	gz       []byte
	diskPath string
}

type combatLogSlicer struct {
	headerVersion []byte
	headerZone    []byte
	headerZoneID  string
	headerMap     []byte

	active              bytes.Buffer
	combatLines         int
	activeZoneID        string
	activeInstID        string
	inPull              bool
	overflow            bool
	tailUntil           time.Time
	tailLines           int
	tailEndLogMs        int64
	hasTailEndLogMs     bool
	lastActivity        time.Time
	lastHostileActivity time.Time
	onLogVersion        func()
}

func (s *combatLogSlicer) feedHeaderLine(line []byte) {
	line = bytes.TrimPrefix(line, utf8BOM)
	ev := combatLogEventName(line)
	switch ev {
	case "COMBAT_LOG_VERSION":
		s.headerVersion = append([]byte(nil), line...)
	case "ZONE_CHANGE":
		nextID := combatLogZoneID(line)
		if nextID != "" && nextID != s.headerZoneID {
			s.headerMap = nil
		}
		s.headerZone = append([]byte(nil), line...)
		s.headerZoneID = nextID
	case "MAP_CHANGE":
		s.headerMap = append([]byte(nil), line...)
	}
}

func (s *combatLogSlicer) feedLine(line []byte, fileName string, now time.Time) []combatPull {
	line = bytes.TrimPrefix(line, utf8BOM)
	if len(line) == 0 || len(line) > combatLogLineLimit {
		return nil
	}
	var ready []combatPull
	if s.inPull && !s.tailUntil.IsZero() && (!now.Before(s.tailUntil) || s.tailLines >= combatLogMaxTailLines) {
		if p, ok := s.emit(fileName); ok {
			ready = append(ready, p)
		}
	}
	if s.inPull && !s.tailUntil.IsZero() && s.hasTailEndLogMs {
		if ts, ok := parseCombatLogTimestampMs(line); ok && ts-s.tailEndLogMs > combatLogTailWindow.Milliseconds() {
			if p, ok := s.emit(fileName); ok {
				ready = append(ready, p)
			}
		}
	}

	ev := combatLogEventName(line)
	switch ev {
	case "COMBAT_LOG_VERSION":
		s.headerVersion = append([]byte(nil), line...)
		if s.onLogVersion != nil {
			s.onLogVersion()
		}
		return ready
	case "ZONE_CHANGE":
		nextID := combatLogZoneID(line)
		prevZoneID := s.headerZoneID
		if prevZoneID == "" {
			prevZoneID = s.activeZoneID
		}
		// Only close an open encounter when moving to a different instance (a mid-fight /reload repeats the same zone or instance ID).
		if s.inPull && nextID != "" && s.activeZoneID != "" && nextID != s.activeZoneID && (s.activeInstID == "" || nextID != s.activeInstID) {
			if p, ok := s.emit(fileName); ok {
				ready = append(ready, p)
			}
		}
		if nextID != "" && nextID != prevZoneID {
			s.headerMap = nil
		}
		s.headerZone = append([]byte(nil), line...)
		s.headerZoneID = nextID
		return ready
	case "MAP_CHANGE":
		s.headerMap = append([]byte(nil), line...)
		if s.inPull {
			s.lastActivity = now
			if !s.overflow {
				s.appendLine(line, false)
			}
		}
		return ready
	case "ENCOUNTER_START":
		if s.inPull {
			if p, ok := s.emit(fileName); ok {
				ready = append(ready, p)
			}
		}
		s.startPull(line, now)
		return ready
	case "ENCOUNTER_END":
		if s.inPull {
			if s.overflow {
				s.resetPull()
			} else {
				s.appendLine(line, false)
				s.tailUntil = now.Add(combatLogTailWindow)
				s.tailLines = 0
				if ts, ok := parseCombatLogTimestampMs(line); ok {
					s.tailEndLogMs = ts
					s.hasTailEndLogMs = true
				} else {
					s.hasTailEndLogMs = false
				}
				s.lastActivity = now
			}
		}
		return ready
	}

	if s.inPull {
		if s.tailUntil.IsZero() && !s.lastHostileActivity.IsZero() && now.Sub(s.lastHostileActivity) >= combatLogInactivityTimeout {
			if p, ok := s.emit(fileName); ok {
				ready = append(ready, p)
			}
			return ready
		}
		s.lastActivity = now
		if s.tailUntil.IsZero() && combatLogHasHostileFlag(line) {
			s.lastHostileActivity = now
		}
		if !s.overflow {
			s.appendLine(line, true)
			if !s.tailUntil.IsZero() {
				s.tailLines++
				if s.tailLines >= combatLogMaxTailLines {
					if p, ok := s.emit(fileName); ok {
						ready = append(ready, p)
					}
				}
			}
		}
	}
	return ready
}

func (s *combatLogSlicer) tick(fileName string, now time.Time) (combatPull, bool) {
	if s.inPull && !s.tailUntil.IsZero() && !now.Before(s.tailUntil) {
		return s.emit(fileName)
	}
	if s.inPull && s.tailUntil.IsZero() && !s.lastHostileActivity.IsZero() && now.Sub(s.lastHostileActivity) >= combatLogInactivityTimeout {
		return s.emit(fileName)
	}
	return combatPull{}, false
}

func (s *combatLogSlicer) flush(fileName string) (combatPull, bool) {
	if !s.inPull {
		return combatPull{}, false
	}
	return s.emit(fileName)
}

func (s *combatLogSlicer) resetPull() {
	s.active = bytes.Buffer{}
	s.combatLines = 0
	s.activeZoneID = ""
	s.activeInstID = ""
	s.inPull = false
	s.overflow = false
	s.tailUntil = time.Time{}
	s.tailLines = 0
	s.tailEndLogMs = 0
	s.hasTailEndLogMs = false
	s.lastActivity = time.Time{}
	s.lastHostileActivity = time.Time{}
}

func (s *combatLogSlicer) startPull(startLine []byte, now time.Time) {
	s.resetPull()
	s.activeZoneID = s.headerZoneID
	s.activeInstID = combatLogField(startLine, 5)
	if s.activeZoneID == "" {
		s.activeZoneID = s.activeInstID
	}
	s.inPull = true
	s.lastActivity = now
	s.lastHostileActivity = now
	if len(s.headerVersion) > 0 {
		s.appendLine(s.headerVersion, false)
	}
	if len(s.headerZone) > 0 {
		s.appendLine(s.headerZone, false)
	}
	if len(s.headerMap) > 0 {
		s.appendLine(s.headerMap, false)
	}
	s.appendLine(startLine, false)
}

func (s *combatLogSlicer) appendLine(line []byte, isCombat bool) {
	if s.active.Len()+len(line)+1 > combatLogMaxRawBytes {
		s.overflow = true
		s.active = bytes.Buffer{}
		s.combatLines = 0
		return
	}
	s.active.Write(line)
	s.active.WriteByte('\n')
	if isCombat {
		s.combatLines++
	}
}

func (s *combatLogSlicer) emit(fileName string) (combatPull, bool) {
	ok := s.inPull && !s.overflow && s.combatLines >= combatLogMinLines && s.active.Len() > 0
	var out combatPull
	if ok {
		buf := s.active.Bytes()
		out = combatPull{fileName: fileName, raw: buf}
	}
	s.resetPull()
	return out, ok
}

func combatLogEventName(line []byte) string {
	sep := bytes.Index(line, []byte("  "))
	if sep < 0 || sep+2 >= len(line) {
		return ""
	}
	rest := line[sep+2:]
	comma := bytes.IndexByte(rest, ',')
	if comma <= 0 {
		return ""
	}
	return string(rest[:comma])
}

func combatLogField(line []byte, idx int) string {
	sep := bytes.Index(line, []byte("  "))
	if sep < 0 || sep+2 >= len(line) {
		return ""
	}
	rest := line[sep+2:]
	cur := 0
	i := 0
	n := len(rest)
	for i <= n {
		if i == n {
			if cur == idx {
				return ""
			}
			break
		}
		start := i
		var val []byte
		if rest[i] == '"' {
			i++
			for i < n {
				if rest[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if rest[i] == '"' {
					i++
					break
				}
				i++
			}
			end := i
			if i > start+1 && rest[i-1] == '"' {
				end = i - 1
			}
			val = rest[start+1 : end]
			if i < n && rest[i] == ',' {
				i++
			}
		} else {
			depth := 0
			for i < n {
				c := rest[i]
				if c == '(' || c == '[' {
					depth++
				} else if c == ')' || c == ']' {
					if depth > 0 {
						depth--
					}
				} else if c == ',' && depth == 0 {
					break
				}
				i++
			}
			val = rest[start:i]
			if i < n && rest[i] == ',' {
				i++
			}
		}
		if cur == idx {
			return strings.TrimSpace(string(val))
		}
		cur++
	}
	return ""
}

func combatLogZoneID(line []byte) string {
	return combatLogField(line, 1)
}

func combatLogFlagIsHostile(raw string) bool {
	if len(raw) <= 2 || raw[0] != '0' || (raw[1] != 'x' && raw[1] != 'X') {
		return false
	}
	v, err := strconv.ParseUint(raw[2:], 16, 64)
	if err != nil {
		return false
	}
	return (v & 0x40) != 0
}

func combatLogHasHostileFlag(line []byte) bool {
	return combatLogFlagIsHostile(combatLogField(line, 3)) || combatLogFlagIsHostile(combatLogField(line, 7))
}

func parseDigits(b []byte) (int, bool) {
	if len(b) == 0 {
		return 0, false
	}
	v := 0
	for _, ch := range b {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		v = v*10 + int(ch-'0')
	}
	return v, true
}

func parseCombatLogTzOffsetMinutes(raw []byte, allowUnsigned bool) int {
	tz := bytes.TrimSpace(raw)
	if len(tz) == 0 {
		return 0
	}
	sign := 1
	signed := false
	if tz[0] == '+' || tz[0] == '-' {
		if tz[0] == '-' {
			sign = -1
		}
		signed = true
		tz = tz[1:]
	} else if !allowUnsigned {
		return 0
	}
	if len(tz) == 0 {
		return 0
	}
	var h, m int
	var ok bool
	if colon := bytes.IndexByte(tz, ':'); colon >= 0 {
		if colon < 1 || colon > 2 || len(tz)-colon-1 != 2 {
			return 0
		}
		if h, ok = parseDigits(tz[:colon]); !ok {
			return 0
		}
		if m, ok = parseDigits(tz[colon+1:]); !ok {
			return 0
		}
	} else if signed && len(tz) == 4 {
		if h, ok = parseDigits(tz[:2]); !ok {
			return 0
		}
		if m, ok = parseDigits(tz[2:]); !ok {
			return 0
		}
	} else if len(tz) >= 1 && len(tz) <= 2 {
		if h, ok = parseDigits(tz); !ok {
			return 0
		}
	} else {
		return 0
	}
	if h < 0 || h > 14 || m < 0 || m >= 60 {
		return 0
	}
	return sign * (h*60 + m)
}

func parseCombatLogTimestampMs(line []byte) (int64, bool) {
	sep := bytes.Index(line, []byte("  "))
	if sep <= 0 {
		return 0, false
	}
	ts := line[:sep]
	space := bytes.IndexByte(ts, ' ')
	if space <= 0 || space+1 >= len(ts) {
		return 0, false
	}
	datePart := ts[:space]
	timePart := ts[space+1:]

	s1 := bytes.IndexByte(datePart, '/')
	if s1 <= 0 || s1+1 >= len(datePart) {
		return 0, false
	}
	month, err := strconv.Atoi(string(datePart[:s1]))
	if err != nil || month < 1 || month > 12 {
		return 0, false
	}
	restDate := datePart[s1+1:]
	year := 2026
	var day int
	if s2 := bytes.IndexByte(restDate, '/'); s2 > 0 {
		day, err = strconv.Atoi(string(restDate[:s2]))
		if err != nil {
			return 0, false
		}
		year, err = strconv.Atoi(string(restDate[s2+1:]))
		if err != nil || year < 1970 || year > 9999 {
			return 0, false
		}
	} else {
		day, err = strconv.Atoi(string(restDate))
		if err != nil {
			return 0, false
		}
	}
	if day < 1 || day > 31 {
		return 0, false
	}

	c1 := bytes.IndexByte(timePart, ':')
	if c1 <= 0 || c1+1 >= len(timePart) {
		return 0, false
	}
	c2 := bytes.IndexByte(timePart[c1+1:], ':')
	if c2 <= 0 {
		return 0, false
	}
	c2 += c1 + 1
	hour, err := strconv.Atoi(string(timePart[:c1]))
	if err != nil || hour < 0 || hour > 23 {
		return 0, false
	}
	min, err := strconv.Atoi(string(timePart[c1+1 : c2]))
	if err != nil || min < 0 || min > 59 {
		return 0, false
	}
	secPart := timePart[c2+1:]
	ms := 0
	offsetMinutes := 0
	if dot := bytes.IndexByte(secPart, '.'); dot >= 0 {
		frac := secPart[dot+1:]
		secPart = secPart[:dot]
		digits := 0
		for digits < len(frac) && digits < 3 {
			ch := frac[digits]
			if ch < '0' || ch > '9' {
				break
			}
			ms = ms*10 + int(ch-'0')
			digits++
		}
		switch digits {
		case 1:
			ms *= 100
		case 2:
			ms *= 10
		}
		rawTz := frac[digits:]
		if len(rawTz) > 0 {
			hasLeadingSpace := rawTz[0] <= ' '
			offsetMinutes = parseCombatLogTzOffsetMinutes(rawTz, digits == 3 && !hasLeadingSpace)
		}
	} else {
		if signIdx := bytes.IndexAny(secPart, "+-"); signIdx > 0 {
			offsetMinutes = parseCombatLogTzOffsetMinutes(secPart[signIdx:], false)
			secPart = secPart[:signIdx]
		}
	}
	sec, ok := parseDigits(secPart)
	if !ok || sec < 0 || sec > 59 {
		return 0, false
	}
	return time.Date(year, time.Month(month), day, hour, min, sec, ms*int(time.Millisecond), time.UTC).UnixMilli() - int64(offsetMinutes)*60_000, true
}

type combatLogTail struct {
	logsDir      string
	initialized  bool
	seen         map[string]struct{}
	path         string
	placed       bool
	offset       int64
	lastMod      time.Time
	lastOpen     time.Time
	head         []byte
	carry        []byte
	skip         bool
	nulAt        int64
	nulSince     time.Time
	buf          []byte
	onLogVersion func()
	readHead     func(*os.File, []byte) (int, error)
	slicer       combatLogSlicer
}

func isCombatLogFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "wowcombatlog") && strings.HasSuffix(lower, ".txt")
}

func measureCombatLogDir(logsDir string) (int64, int) {
	if logsDir == "" {
		return 0, 0
	}
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return 0, 0
	}
	var total int64
	var count int
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 || !isCombatLogFile(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if sz := info.Size(); sz > 0 {
			total += sz
		}
		count++
	}
	return total, count
}

func scanCombatLogs(logsDir string) (string, []string, bool) {
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return "", nil, false
	}
	var bestPath string
	var bestName string
	var bestMod time.Time
	var names []string
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 || !isCombatLogFile(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		names = append(names, e.Name())
		mod := info.ModTime()
		if bestPath == "" || mod.After(bestMod) || (mod.Equal(bestMod) && e.Name() > bestName) {
			bestPath = filepath.Join(logsDir, e.Name())
			bestName = e.Name()
			bestMod = mod
		}
	}
	return bestPath, names, true
}

func (t *combatLogTail) read(now time.Time) []combatPull {
	var out []combatPull
	t.slicer.onLogVersion = t.onLogVersion
	newest, names, ok := scanCombatLogs(t.logsDir)
	if !t.initialized {
		t.seen = make(map[string]struct{}, len(names))
		for _, name := range names {
			t.seen[name] = struct{}{}
		}
		t.initialized = true
	} else if ok && len(t.seen) > 0 {
		present := make(map[string]struct{}, len(names))
		for _, name := range names {
			present[name] = struct{}{}
		}
		for name := range t.seen {
			if _, exists := present[name]; !exists {
				delete(t.seen, name)
			}
		}
	}
	if newest == "" {
		if t.path != "" {
			if p, ok := t.slicer.flush(filepath.Base(t.path)); ok {
				out = append(out, p)
			}
			t.resetFile("", true)
		}
		return out
	}

	if newest != t.path {
		if t.path != "" {
			if t.placed {
				out = append(out, t.drainCurrentFile(now)...)
			}
			if p, ok := t.slicer.flush(filepath.Base(t.path)); ok {
				out = append(out, p)
			}
		}
		if t.seen == nil {
			t.seen = make(map[string]struct{})
		}
		base := filepath.Base(newest)
		_, wasSeen := t.seen[base]
		t.seen[base] = struct{}{}
		// Only a file not present at startup and never previously tailed starts from byte 0.
		startAtZero := !wasSeen
		t.resetFile(newest, startAtZero)
	}

	fileName := filepath.Base(t.path)
	if p, ok := t.slicer.tick(fileName, now); ok {
		out = append(out, p)
	}

	if t.placed {
		info, err := os.Stat(t.path)
		if err != nil {
			if p, ok := t.slicer.flush(fileName); ok {
				out = append(out, p)
			}
			t.resetFile("", true)
			return out
		}
		if info.Size() == t.offset && info.ModTime().Equal(t.lastMod) && now.Sub(t.lastOpen) < time.Second {
			return out
		}
	}

	f, err := openShared(t.path)
	if err != nil {
		return out
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return out
	}

	head := make([]byte, combatLogHeadBytes)
	var hn int
	if t.readHead != nil {
		hn, err = t.readHead(f, head)
	} else {
		hn, err = f.ReadAt(head, 0)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return out
	}
	head = head[:hn]
	if i := bytes.IndexByte(head, 0); i >= 0 {
		head = head[:i]
	}

	switch {
	case !t.placed:
		t.placed = true
		t.offset = info.Size()
		t.probeInitialHeaders(f, info.Size())
	case info.Size() < t.offset || !bytes.HasPrefix(head, t.head):
		if p, ok := t.slicer.flush(fileName); ok {
			out = append(out, p)
		}
		t.resetFile(t.path, true)
	}
	t.lastMod, t.lastOpen = info.ModTime(), now
	t.head = head

	out = append(out, t.readFromFile(f, fileName, now, false)...)
	if p, ok := t.slicer.tick(fileName, now); ok {
		out = append(out, p)
	}
	return out
}

func (t *combatLogTail) drainCurrentFile(now time.Time) []combatPull {
	f, err := openShared(t.path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() <= t.offset {
		return nil
	}
	return t.readFromFile(f, filepath.Base(t.path), now, true)
}

func (t *combatLogTail) readFromFile(f *os.File, fileName string, now time.Time, forceSkipNul bool) []combatPull {
	if t.buf == nil {
		t.buf = make([]byte, 256<<10)
	}
	var out []combatPull
	for {
		n, err := f.ReadAt(t.buf, t.offset)
		chunk := t.buf[:n]
		for len(chunk) > 0 {
			i := bytes.IndexByte(chunk, 0)
			if i < 0 {
				t.nulSince = time.Time{}
				t.offset += int64(len(chunk))
				out = append(out, t.feedChunk(chunk, fileName, now)...)
				chunk = nil
				continue
			}
			if i > 0 {
				t.nulSince = time.Time{}
				t.offset += int64(i)
				out = append(out, t.feedChunk(chunk[:i], fileName, now)...)
				if !forceSkipNul {
					t.nulAt = t.offset
					t.nulSince = now
					return out
				}
				chunk = chunk[i:]
				continue
			}
			if !forceSkipNul {
				if t.nulSince.IsZero() || t.nulAt != t.offset {
					t.nulAt = t.offset
					t.nulSince = now
					return out
				}
				if now.Sub(t.nulSince) < combatLogNulGrace {
					return out
				}
			}
			skip := 0
			for skip < len(chunk) && chunk[skip] == 0 {
				skip++
			}
			t.offset += int64(skip)
			t.nulAt = t.offset
			t.carry = nil
			t.skip = false
			chunk = chunk[skip:]
		}
		if err != nil || n == 0 {
			break
		}
	}
	return out
}

func (t *combatLogTail) flush() []combatPull {
	if t.path == "" {
		return nil
	}
	if p, ok := t.slicer.flush(filepath.Base(t.path)); ok {
		return []combatPull{p}
	}
	return nil
}

func (t *combatLogTail) resetFile(path string, placed bool) {
	t.path = path
	t.placed = placed
	t.offset = 0
	t.lastMod = time.Time{}
	t.lastOpen = time.Time{}
	t.head = nil
	t.carry = nil
	t.skip = false
	t.nulAt = 0
	t.nulSince = time.Time{}
	t.slicer = combatLogSlicer{onLogVersion: t.onLogVersion}
}

func (t *combatLogTail) scanHeaderSlice(data []byte, skipPartialFirst bool) {
	if i := bytes.IndexByte(data, 0); i >= 0 {
		data = data[:i]
	}
	if skipPartialFirst {
		nl := bytes.IndexByte(data, '\n')
		if nl < 0 {
			return
		}
		data = data[nl+1:]
	}
	for len(data) > 0 {
		nl := bytes.IndexByte(data, '\n')
		if nl < 0 {
			break
		}
		line := bytes.TrimPrefix(bytes.TrimRight(data[:nl], "\r"), utf8BOM)
		data = data[nl+1:]
		t.slicer.feedHeaderLine(line)
	}
}

func (t *combatLogTail) probeInitialHeaders(f *os.File, size int64) {
	headBuf := make([]byte, combatLogHeaderProbe)
	hn, _ := f.ReadAt(headBuf, 0)
	t.scanHeaderSlice(headBuf[:hn], false)

	// Drop byte-0 zone/map headers when an unscanned gap exists so stale zones never tag new pulls.
	if size > combatLogTailHeaderProbe+combatLogHeaderProbe {
		t.slicer.headerZone = nil
		t.slicer.headerZoneID = ""
		t.slicer.headerMap = nil
	}

	// When attaching mid-raid to a large existing file, also scan the tail for the latest zone and map headers.
	if size > combatLogHeaderProbe {
		start := size - combatLogTailHeaderProbe
		if start < 0 {
			start = 0
		}
		tailBuf := make([]byte, size-start)
		tn, _ := f.ReadAt(tailBuf, start)
		t.scanHeaderSlice(tailBuf[:tn], start > 0)
	}
}

func (t *combatLogTail) feedChunk(chunk []byte, fileName string, now time.Time) []combatPull {
	var out []combatPull
	for len(chunk) > 0 {
		end := bytes.IndexByte(chunk, '\n')
		if end < 0 {
			if t.skip || len(t.carry)+len(chunk) > combatLogLineLimit {
				t.carry, t.skip = nil, true
			} else {
				t.carry = append(t.carry, chunk...)
			}
			break
		}
		line := chunk[:end]
		chunk = chunk[end+1:]
		if t.skip {
			t.skip = false
			continue
		}
		if len(t.carry) > 0 {
			line = append(t.carry, line...)
			t.carry = nil
		}
		line = bytes.TrimPrefix(bytes.TrimRight(line, "\r"), utf8BOM)
		out = append(out, t.slicer.feedLine(line, fileName, now)...)
	}
	return out
}

type combatLogSyncer struct {
	account       *accountStore
	endpoint      string
	client        *http.Client
	now           func() time.Time
	onChange      func()
	onUploaded    func()
	onLogVersion  func()
	pendingDir    string
	maxQueue      int
	maxQueueBytes int64

	mu           sync.Mutex
	queue        []queuedCombatPull
	queueBytes   int64
	nextID       uint64
	inFlight     bool
	notify       chan struct{}
	idle         chan struct{}
	retryAttempt int
	nextRetryAt  time.Time
	uploaded     int
	lastPull     *syncedCombatLogSummary
	lastErr      string
	epoch        uint64
	dirBytes     int64
	dirFileCount int
	dirCheckedAt time.Time
}

func newCombatLogSyncer(account *accountStore, onChange func()) *combatLogSyncer {
	return &combatLogSyncer{
		account:  account,
		endpoint: thottMCPURL + "/sync/logs",
		client:   &http.Client{Timeout: 30 * time.Second},
		now:      time.Now,
		onChange: onChange,
		notify:   make(chan struct{}, 1),
		idle:     make(chan struct{}, 1),
	}
}

func (c *combatLogSyncer) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *combatLogSyncer) queueLimit() int {
	if c.maxQueue > 0 {
		return c.maxQueue
	}
	return combatLogMaxQueue
}

func (c *combatLogSyncer) queueByteLimit() int64 {
	if c.maxQueueBytes > 0 {
		return c.maxQueueBytes
	}
	return combatLogMaxQueueBytes
}

func (c *combatLogSyncer) setPendingDir(dir string, load bool) {
	c.mu.Lock()
	c.pendingDir = dir
	c.mu.Unlock()
	if dir == "" {
		return
	}
	if load {
		c.loadPending()
	} else {
		removePendingFiles(nil, dir)
	}
}

func (c *combatLogSyncer) loadPending() {
	c.mu.Lock()
	dir := c.pendingDir
	limit := c.queueLimit()
	byteLimit := c.queueByteLimit()
	c.mu.Unlock()
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		if strings.HasPrefix(name, ".") {
			if strings.Contains(name, ".gz-") {
				_ = os.Remove(filepath.Join(dir, name))
			}
			continue
		}
		if !strings.HasSuffix(name, ".gz") {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)

	// Walk newest-to-oldest within count/byte caps so excess older files are removed without reading into RAM.
	var loaded []queuedCombatPull
	var loadedBytes int64
	hitCap := false
	for i := len(names) - 1; i >= 0; i-- {
		p := filepath.Join(dir, names[i])
		if hitCap {
			_ = os.Remove(p)
			continue
		}
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > combatLogMaxGzBytes {
			_ = os.Remove(p)
			continue
		}
		if len(loaded) >= limit || (len(loaded) > 0 && loadedBytes+info.Size() > byteLimit) {
			hitCap = true
			_ = os.Remove(p)
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil || len(data) == 0 || len(data) > combatLogMaxGzBytes {
			_ = os.Remove(p)
			continue
		}
		if len(loaded) > 0 && loadedBytes+int64(len(data)) > byteLimit {
			hitCap = true
			_ = os.Remove(p)
			continue
		}
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			_ = os.Remove(p)
			continue
		}
		fileName := sanitizeGzipName(gz.Name)
		_ = gz.Close()
		loaded = append(loaded, queuedCombatPull{
			fileName: fileName,
			gz:       data,
			diskPath: p,
		})
		loadedBytes += int64(len(data))
	}
	if len(loaded) == 0 {
		return
	}
	// Restore oldest-to-newest FIFO order.
	for i, j := 0, len(loaded)-1; i < j; i, j = i+1, j-1 {
		loaded[i], loaded[j] = loaded[j], loaded[i]
	}

	var toDelete []string
	c.mu.Lock()
	limit = c.queueLimit()
	byteLimit = c.queueByteLimit()
	for _, item := range loaded {
		c.nextID++
		item.id = c.nextID
		itemBytes := int64(len(item.gz))
		for len(c.queue) > 0 && (len(c.queue) >= limit || c.queueBytes+itemBytes > byteLimit) {
			evictIdx := 0
			if c.inFlight && len(c.queue) > 1 {
				evictIdx = 1
			} else if c.inFlight && len(c.queue) == 1 && limit > 1 {
				break
			}
			evicted := c.removeAtLocked(evictIdx)
			if evicted.diskPath != "" {
				toDelete = append(toDelete, evicted.diskPath)
			}
		}
		c.queue = append(c.queue, item)
		c.queueBytes += itemBytes
	}
	hasWork := len(c.queue) > 0
	c.mu.Unlock()

	removePendingFiles(toDelete, "")
	if hasWork {
		select {
		case c.notify <- struct{}{}:
		default:
		}
	}
}

func removePendingFiles(paths []string, clearDir string) {
	for _, p := range paths {
		if p != "" {
			_ = os.Remove(p)
		}
	}
	if clearDir == "" {
		return
	}
	entries, err := os.ReadDir(clearDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := e.Name()
		if strings.HasSuffix(name, ".gz") || (strings.HasPrefix(name, ".") && strings.Contains(name, ".gz-")) {
			_ = os.Remove(filepath.Join(clearDir, name))
		}
	}
}

func (c *combatLogSyncer) reset() {
	c.mu.Lock()
	paths := c.clearQueueLocked()
	dir := c.pendingDir
	c.uploaded = 0
	c.lastPull = nil
	c.lastErr = ""
	c.epoch++
	c.mu.Unlock()
	removePendingFiles(paths, dir)
	c.signalIdle()
}

func (c *combatLogSyncer) clearPending() {
	c.mu.Lock()
	paths := c.clearQueueLocked()
	dir := c.pendingDir
	c.lastErr = ""
	c.epoch++
	c.mu.Unlock()
	removePendingFiles(paths, dir)
	c.signalIdle()
}

func (c *combatLogSyncer) hasPending() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.queue) > 0
}

func (c *combatLogSyncer) clearQueueLocked() []string {
	var paths []string
	for i := range c.queue {
		if c.queue[i].diskPath != "" {
			paths = append(paths, c.queue[i].diskPath)
		}
		c.queue[i] = queuedCombatPull{}
	}
	c.queue = nil
	c.queueBytes = 0
	c.retryAttempt = 0
	c.nextRetryAt = time.Time{}
	return paths
}

func (c *combatLogSyncer) removeAtLocked(idx int) queuedCombatPull {
	if idx < 0 || idx >= len(c.queue) {
		return queuedCombatPull{}
	}
	item := c.queue[idx]
	c.queueBytes -= int64(len(item.gz))
	if c.queueBytes < 0 {
		c.queueBytes = 0
	}
	copy(c.queue[idx:], c.queue[idx+1:])
	c.queue[len(c.queue)-1] = queuedCombatPull{}
	c.queue = c.queue[:len(c.queue)-1]
	if len(c.queue) == 0 {
		c.queue = nil
		c.queueBytes = 0
	}
	return item
}

func (c *combatLogSyncer) popHeadIfIDLocked(id uint64) (string, bool) {
	if len(c.queue) == 0 || c.queue[0].id != id {
		return "", false
	}
	item := c.removeAtLocked(0)
	return item.diskPath, true
}

func (c *combatLogSyncer) signalIdle() {
	select {
	case c.idle <- struct{}{}:
	default:
	}
}

func (c *combatLogSyncer) status() (*syncedCombatLogSummary, int, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var cp *syncedCombatLogSummary
	if c.lastPull != nil {
		v := *c.lastPull
		cp = &v
	}
	return cp, c.uploaded, c.lastErr
}

func (c *combatLogSyncer) dirStats() (int64, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dirBytes, c.dirFileCount
}

func (c *combatLogSyncer) dirStatsDue() bool {
	now := c.clock()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dirCheckedAt.IsZero() || now.Sub(c.dirCheckedAt) >= combatLogDirMeasureInterval
}

func (c *combatLogSyncer) clearDirStats() {
	c.mu.Lock()
	c.dirBytes = 0
	c.dirFileCount = 0
	c.dirCheckedAt = time.Time{}
	c.mu.Unlock()
}

func (c *combatLogSyncer) refreshDirStats(wowDir string, force bool) {
	if wowDir == "" {
		return
	}
	now := c.clock()
	c.mu.Lock()
	if !force && !c.dirCheckedAt.IsZero() && now.Sub(c.dirCheckedAt) < combatLogDirMeasureInterval {
		c.mu.Unlock()
		return
	}
	epoch := c.epoch
	c.dirCheckedAt = now
	c.mu.Unlock()

	total, count := measureCombatLogDir(filepath.Join(wowDir, "Logs"))
	c.mu.Lock()
	if c.epoch != epoch || !c.dirCheckedAt.Equal(now) {
		c.mu.Unlock()
		return
	}
	changed := c.dirBytes != total || c.dirFileCount != count
	c.dirBytes = total
	c.dirFileCount = count
	c.mu.Unlock()
	if changed && c.onChange != nil {
		c.onChange()
	}
}

func (c *combatLogSyncer) enqueue(pull combatPull) {
	if len(pull.raw) == 0 {
		return
	}
	fileName := sanitizeGzipName(pull.fileName)
	gz, err := gzipRawBytes(pull.raw, fileName)
	if err != nil || len(gz) > combatLogMaxGzBytes {
		logf("Skipped combat pull from %s: compressed size %d bytes exceeds limit", fileName, len(gz))
		return
	}

	c.mu.Lock()
	c.nextID++
	id := c.nextID
	epoch := c.epoch
	pendingDir := c.pendingDir
	c.mu.Unlock()

	var diskPath string
	if pendingDir != "" {
		if err := os.MkdirAll(pendingDir, 0o700); err != nil {
			logf("Couldn't create pending combat logs folder: %v", err)
		} else {
			name := fmt.Sprintf("%020d-%06d.gz", c.clock().UnixNano(), id)
			candidate := filepath.Join(pendingDir, name)
			if err := writeFileAtomic(candidate, gz); err != nil {
				logf("Couldn't persist pending combat log: %v", err)
			} else {
				diskPath = candidate
			}
		}
	}

	item := queuedCombatPull{id: id, fileName: fileName, gz: gz, diskPath: diskPath}
	var toDelete []string

	c.mu.Lock()
	if c.epoch != epoch {
		c.mu.Unlock()
		if diskPath != "" {
			_ = os.Remove(diskPath)
		}
		return
	}
	limit := c.queueLimit()
	byteLimit := c.queueByteLimit()
	itemBytes := int64(len(gz))
	for len(c.queue) > 0 && (len(c.queue) >= limit || c.queueBytes+itemBytes > byteLimit) {
		evictIdx := 0
		if c.inFlight && len(c.queue) > 1 {
			evictIdx = 1
		} else if c.inFlight && len(c.queue) == 1 && limit > 1 {
			break
		}
		evicted := c.removeAtLocked(evictIdx)
		if evicted.diskPath != "" {
			toDelete = append(toDelete, evicted.diskPath)
		}
	}
	c.queue = append(c.queue, item)
	c.queueBytes += itemBytes
	c.mu.Unlock()

	removePendingFiles(toDelete, "")
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

func (c *combatLogSyncer) drain(timeout time.Duration) {
	if timeout <= 0 {
		timeout = combatLogDrainTimeout
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		c.mu.Lock()
		done := (len(c.queue) == 0 || !c.nextRetryAt.IsZero()) && !c.inFlight
		c.mu.Unlock()
		if done {
			return
		}
		select {
		case <-deadline.C:
			return
		case <-c.idle:
		}
	}
}

func (c *combatLogSyncer) runUploader(ctx context.Context) {
	for {
		c.mu.Lock()
		hasWork := len(c.queue) > 0
		nextAt := c.nextRetryAt
		c.mu.Unlock()

		if hasWork {
			wait := nextAt.Sub(c.clock())
			if !nextAt.IsZero() && wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				case <-c.notify:
					timer.Stop()
				}
				continue
			}
			c.uploadNext(ctx)
			continue
		}

		c.signalIdle()
		select {
		case <-ctx.Done():
			return
		case <-c.notify:
		}
	}
}

func (c *combatLogSyncer) watch(ctx context.Context, wowDir string, flushOnStop *atomic.Bool, ready chan<- struct{}) {
	t := &combatLogTail{
		logsDir:      filepath.Join(wowDir, "Logs"),
		onLogVersion: c.onLogVersion,
	}
	t.read(c.clock())
	if ready != nil {
		close(ready)
	}
	c.refreshDirStats(wowDir, true)
	tick := time.NewTicker(combatLogPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			if flushOnStop != nil && flushOnStop.Load() {
				for _, p := range t.read(c.clock()) {
					c.enqueue(p)
				}
				for _, p := range t.flush() {
					c.enqueue(p)
				}
			}
			return
		case <-tick.C:
			for _, p := range t.read(c.clock()) {
				c.enqueue(p)
			}
			c.refreshDirStats(wowDir, false)
		}
	}
}

const combatLogMaxFileNameBytes = 80

func sanitizeGzipName(name string) string {
	if name == "" {
		return "WoWCombatLog.txt"
	}
	base := strings.TrimSpace(filepath.Base(name))
	if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
		return "WoWCombatLog.txt"
	}
	var b strings.Builder
	for i := 0; i < len(base); i++ {
		if ch := base[i]; ch >= 0x20 && ch <= 0x7E {
			b.WriteByte(ch)
			if b.Len() >= combatLogMaxFileNameBytes {
				break
			}
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" || out == "." || out == ".." {
		return "WoWCombatLog.txt"
	}
	return out
}

func gzipRawBytes(raw []byte, fileName string) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if fileName != "" {
		gz.Name = sanitizeGzipName(fileName)
	}
	if _, err := gz.Write(raw); err != nil {
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (c *combatLogSyncer) uploadNext(ctx context.Context) {
	c.mu.Lock()
	if len(c.queue) == 0 {
		c.mu.Unlock()
		return
	}
	pull := c.queue[0]
	epoch := c.epoch
	c.inFlight = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.inFlight = false
		c.mu.Unlock()
		c.signalIdle()
	}()

	if c.account == nil || !c.account.signedIn() {
		c.dropHead(epoch, pull.id)
		return
	}

	resp, err := c.account.doAuthed(ctx, c.client, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(pull.gz))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		req.Header.Set("Content-Encoding", "gzip")
		if pull.fileName != "" {
			req.Header.Set("X-Thott-Log-File", pull.fileName)
		}
		return req, nil
	})
	if err != nil {
		if (ctx != nil && ctx.Err() != nil) || !c.account.signedIn() {
			return
		}
		c.scheduleRetry(epoch, 0, offlineMessage)
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))

	if resp.StatusCode == http.StatusUnauthorized {
		c.dropHead(epoch, pull.id)
		return
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		var errBody struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &errBody)
		if errBody.Error == "LOG_LIMIT_REACHED" {
			logf("Combat log not saved: saved log limit reached for this account")
			c.dropHeadWithError(epoch, pull.id, "Saved combat log limit reached for your account.")
			return
		}
		ra := parseRetryAfter(resp.Header.Get("Retry-After"))
		c.scheduleRetry(epoch, ra, "Combat log uploads paused briefly; retrying automatically.")
		return
	}
	if resp.StatusCode >= 500 {
		ra := parseRetryAfter(resp.Header.Get("Retry-After"))
		c.scheduleRetry(epoch, ra, "")
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		logf("Combat log upload rejected (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
		c.dropHead(epoch, pull.id)
		return
	}

	var parsed struct {
		OK    bool `json:"ok"`
		Saved []struct {
			ID          string  `json:"id"`
			URL         string  `json:"url"`
			BossName    string  `json:"bossName"`
			ZoneName    string  `json:"zoneName"`
			Kill        *bool   `json:"kill"`
			DurationSec float64 `json:"durationSec"`
			PlayerCount int     `json:"playerCount"`
		} `json:"saved"`
		Failed []struct {
			Index    int    `json:"index"`
			BossName string `json:"bossName"`
			Error    string `json:"error"`
			Status   int    `json:"status"`
		} `json:"failed"`
	}
	_ = json.Unmarshal(body, &parsed)

	now := c.clock()
	if !parsed.OK && len(parsed.Failed) > 0 {
		savedAny := false
		c.mu.Lock()
		if c.epoch != epoch {
			c.mu.Unlock()
			return
		}
		if len(parsed.Saved) > 0 {
			savedAny = true
			last := parsed.Saved[len(parsed.Saved)-1]
			c.uploaded += len(parsed.Saved)
			c.lastPull = &syncedCombatLogSummary{
				ID:          last.ID,
				URL:         last.URL,
				BossName:    last.BossName,
				ZoneName:    last.ZoneName,
				Kill:        last.Kill,
				DurationSec: last.DurationSec,
				PlayerCount: last.PlayerCount,
				UploadedAt:  now.Unix(),
			}
			logf("Uploaded combat log: %s (%s)", last.BossName, last.ID)
		}
		c.mu.Unlock()
		if savedAny && c.onUploaded != nil {
			c.onUploaded()
		}

		retryable := false
		limitReached := false
		for _, failed := range parsed.Failed {
			if failed.Status >= 500 || failed.Error == "RATE_LIMITED" {
				retryable = true
			} else if failed.Error == "LOG_LIMIT_REACHED" {
				limitReached = true
			}
		}
		if retryable {
			c.scheduleRetry(epoch, parseRetryAfter(resp.Header.Get("Retry-After")), "")
			if savedAny && c.onChange != nil {
				c.onChange()
			}
			return
		}
		if limitReached {
			logf("Combat log not saved: saved log limit reached for this account")
			c.dropHeadWithError(epoch, pull.id, "Saved combat log limit reached for your account.")
			if savedAny && c.onChange != nil {
				c.onChange()
			}
			return
		}
		logf("Combat log upload had %d non-retryable failed encounter(s)", len(parsed.Failed))
		c.dropHead(epoch, pull.id)
		if c.onChange != nil {
			c.onChange()
		}
		return
	}

	var removePath string
	savedAny := false
	c.mu.Lock()
	if c.epoch != epoch {
		c.mu.Unlock()
		return
	}
	removePath, _ = c.popHeadIfIDLocked(pull.id)
	c.retryAttempt = 0
	c.nextRetryAt = time.Time{}
	c.lastErr = ""
	if len(parsed.Saved) > 0 {
		savedAny = true
		last := parsed.Saved[len(parsed.Saved)-1]
		c.uploaded += len(parsed.Saved)
		c.lastPull = &syncedCombatLogSummary{
			ID:          last.ID,
			URL:         last.URL,
			BossName:    last.BossName,
			ZoneName:    last.ZoneName,
			Kill:        last.Kill,
			DurationSec: last.DurationSec,
			PlayerCount: last.PlayerCount,
			UploadedAt:  now.Unix(),
		}
		logf("Uploaded combat log: %s (%s)", last.BossName, last.ID)
	}
	c.mu.Unlock()
	if removePath != "" {
		_ = os.Remove(removePath)
	}
	if savedAny && c.onUploaded != nil {
		c.onUploaded()
	}
	if c.onChange != nil {
		c.onChange()
	}
}

func (c *combatLogSyncer) dropHead(epoch uint64, id uint64) {
	var removePath string
	c.mu.Lock()
	if c.epoch == epoch {
		if p, ok := c.popHeadIfIDLocked(id); ok {
			removePath = p
			c.retryAttempt = 0
			c.nextRetryAt = time.Time{}
		}
	}
	c.mu.Unlock()
	if removePath != "" {
		_ = os.Remove(removePath)
	}
}

func (c *combatLogSyncer) dropHeadWithError(epoch uint64, id uint64, errMsg string) {
	var removePath string
	c.mu.Lock()
	if c.epoch != epoch {
		c.mu.Unlock()
		return
	}
	if p, ok := c.popHeadIfIDLocked(id); ok {
		removePath = p
		c.retryAttempt = 0
		c.nextRetryAt = time.Time{}
	}
	changed := c.lastErr != errMsg
	c.lastErr = errMsg
	c.mu.Unlock()
	if removePath != "" {
		_ = os.Remove(removePath)
	}
	if changed && c.onChange != nil {
		c.onChange()
	}
}

func (c *combatLogSyncer) scheduleRetry(epoch uint64, minWait time.Duration, errMsg string) {
	c.mu.Lock()
	if c.epoch != epoch {
		c.mu.Unlock()
		return
	}
	delay := fullJitterBackoff(c.retryAttempt, 10*time.Second, 15*time.Minute, minWait)
	c.retryAttempt++
	c.nextRetryAt = c.clock().Add(delay)
	changed := errMsg != "" && c.lastErr != errMsg
	if errMsg != "" {
		c.lastErr = errMsg
	}
	c.mu.Unlock()
	if changed && c.onChange != nil {
		c.onChange()
	}
}

func writeCombatLogConfig(wowDir string, enabled bool) error {
	if wowDir == "" {
		return fs.ErrNotExist
	}
	addonDir := filepath.Join(addOnsDir(wowDir), "thott-bot-chat")
	info, err := os.Stat(addonDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fs.ErrNotExist
		}
		return err
	}
	if !info.IsDir() {
		return fs.ErrNotExist
	}
	val := "false"
	if enabled {
		val = "true"
	}
	lua := []byte("-- Updated by the thott.bot desktop app.\nthott_bot_auto_combat_log = " + val + "\n")
	return writeFileAtomic(filepath.Join(addonDir, "CombatLogConfig.lua"), lua)
}
