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
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func handlerClient(h http.HandlerFunc) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			h(rec, req)
			res := rec.Result()
			res.Request = req
			return res, nil
		}),
	}
}

func sampleCombatPullLines(boss string, count int) string {
	var b strings.Builder
	b.WriteString("12/19/2026 20:00:01.000-6  ENCOUNTER_START,2772,\"" + boss + "\",1,5,90\n")
	for i := 0; i < count; i++ {
		fmt.Fprintf(&b, "12/19/2026 20:00:%02d.100-6  SPELL_DAMAGE,Player-1-00000001,\"Nocc-Forever\",0x514,0x0,Creature-0-1-90-0-7800-00000001,\"%s\",0x10a48,0x0,78,\"Heroic Strike\",0x1,450\n", 2+(i%50), boss)
	}
	b.WriteString("12/19/2026 20:00:30.000-6  ENCOUNTER_END,2772,\"" + boss + "\",1,5,1,29000\n")
	b.WriteString("12/19/2026 20:00:30.015-6  UNIT_DIED,0000000000000000,nil,0x80000000,0x80000000,Creature-0-1-90-0-7800-00000001,\"" + boss + "\",0x10a48,0x0\n")
	return b.String()
}

func TestCombatLogTailSeeksEOFOnExistingAndSlicesNewPullWithHeaders(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(logsDir, "WoWCombatLog-121926_195500.txt")
	initial := "12/19/2026 19:55:00.000-6  COMBAT_LOG_VERSION,22,ADVANCED_LOG_ENABLED,1,BUILD_VERSION,1.60.1,PROJECT_ID,2\n" +
		"12/19/2026 19:55:00.100-6  ZONE_CHANGE,90,\"Gnomeregan\",1\n" +
		sampleCombatPullLines("Old Boss", 20)
	if err := os.WriteFile(logFile, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	tail := &combatLogTail{logsDir: logsDir}

	// First read seeks to EOF so historical pulls are never re-uploaded.
	if got := tail.read(now); len(got) != 0 {
		t.Fatalf("expected 0 pulls on initial EOF seek, got %d", len(got))
	}

	// Append a live pull and verify the +500ms tail includes post-ENCOUNTER_END UNIT_DIED and initial headers.
	f, err := os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(sampleCombatPullLines("Mekgineer Thermaplugg", 16)); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	// Immediately after ENCOUNTER_END, pull waits in the tail window.
	if got := tail.read(now.Add(100 * time.Millisecond)); len(got) != 0 {
		t.Fatalf("expected pull to wait for tail window, got %d", len(got))
	}

	// Once tail window passes, pull emits with headers + UNIT_DIED tail intact.
	pulls := tail.read(now.Add(700 * time.Millisecond))
	if len(pulls) != 1 {
		t.Fatalf("expected 1 pull after tail window, got %d", len(pulls))
	}
	text := string(pulls[0].raw)
	for _, want := range []string{"COMBAT_LOG_VERSION,22", "ZONE_CHANGE,90", "Mekgineer Thermaplugg", "ENCOUNTER_END", "UNIT_DIED"} {
		if !strings.Contains(text, want) {
			t.Fatalf("sliced pull missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Old Boss") {
		t.Fatalf("sliced pull leaked historical encounter")
	}
}

func TestCombatLogTailFollowsLogRotationFromByteZero(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(logsDir, "WoWCombatLog-121926_190000.txt")
	if err := os.WriteFile(first, []byte("12/19/2026 19:00:00.000-6  COMBAT_LOG_VERSION,22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	tail := &combatLogTail{logsDir: logsDir}
	tail.read(now)

	// New combat log file appears after /combatlog restart: must read from byte 0.
	second := filepath.Join(logsDir, "WoWCombatLog-121926_200500.txt")
	content := "12/19/2026 20:05:00.000-6  COMBAT_LOG_VERSION,22,ADVANCED_LOG_ENABLED,1,BUILD_VERSION,1.60.1,PROJECT_ID,2\n" +
		sampleCombatPullLines("Rethilgore", 18)
	if err := os.WriteFile(second, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(second, future, future)

	tail.read(now.Add(1 * time.Second))
	pulls := tail.read(now.Add(2 * time.Second))
	if len(pulls) != 1 || !strings.Contains(string(pulls[0].raw), "Rethilgore") {
		t.Fatalf("expected rotated file pull to be captured from byte 0, got %d pulls", len(pulls))
	}
}

func TestCombatLogTailDrainsPreviousFileBeforeRotationAndNeverReplaysSeenFiles(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(logsDir, "WoWCombatLog-121926_180000.txt")
	curFile := filepath.Join(logsDir, "WoWCombatLog-121926_190000.txt")
	if err := os.WriteFile(oldFile, []byte("12/19/2026 18:00:00.000-6  COMBAT_LOG_VERSION,22\n"+sampleCombatPullLines("Historical Boss", 18)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(curFile, []byte("12/19/2026 19:00:00.000-6  COMBAT_LOG_VERSION,22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().Add(-10 * time.Second)
	t1 := time.Now().Add(-5 * time.Second)
	_ = os.Chtimes(oldFile, t0, t0)
	_ = os.Chtimes(curFile, t1, t1)

	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	tail := &combatLogTail{logsDir: logsDir}
	if got := tail.read(now); len(got) != 0 {
		t.Fatalf("expected 0 pulls on initial scan, got %d", len(got))
	}

	// Start a pull in curFile, then finish it AND create a brand-new rotated file before the next poll.
	f, err := os.OpenFile(curFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("12/19/2026 20:00:01.000-6  ENCOUNTER_START,2772,\"Drained Boss\",1,5,90\n")
	f.Close()
	tail.read(now.Add(100 * time.Millisecond))

	f, err = os.OpenFile(curFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	var tailRest strings.Builder
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&tailRest, "12/19/2026 20:00:%02d.100-6  SPELL_DAMAGE,Player-1-00000001,\"Nocc-Forever\",0x514,0x0,Creature-0-1-90-0-7800-00000001,\"Drained Boss\",0x10a48,0x0,78,\"Heroic Strike\",0x1,450\n", 2+i)
	}
	tailRest.WriteString("12/19/2026 20:00:30.000-6  ENCOUNTER_END,2772,\"Drained Boss\",1,5,1,29000\n")
	_, _ = f.WriteString(tailRest.String())
	f.Close()

	newFile := filepath.Join(logsDir, "WoWCombatLog-121926_200500.txt")
	if err := os.WriteFile(newFile, []byte("12/19/2026 20:05:00.000-6  COMBAT_LOG_VERSION,22\n"+sampleCombatPullLines("Rotated Boss", 16)), 0o644); err != nil {
		t.Fatal(err)
	}
	t2 := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(newFile, t2, t2)

	pulls := tail.read(now.Add(500 * time.Millisecond))
	if len(pulls) != 1 || !strings.Contains(string(pulls[0].raw), "Drained Boss") || !strings.Contains(string(pulls[0].raw), "ENCOUNTER_END") {
		t.Fatalf("expected final drain of previous file before rotation, got %d pulls", len(pulls))
	}
	pulls = tail.read(now.Add(1200 * time.Millisecond))
	if len(pulls) != 1 || !strings.Contains(string(pulls[0].raw), "Rotated Boss") {
		t.Fatalf("expected new rotated file pull, got %d pulls", len(pulls))
	}

	// Delete curFile and newFile so newest falls back to pre-existing oldFile: must NOT replay Historical Boss.
	_ = os.Remove(curFile)
	_ = os.Remove(newFile)
	if got := tail.read(now.Add(2 * time.Second)); len(got) != 0 {
		t.Fatalf("expected 0 pulls when falling back to previously seen file, got %d", len(got))
	}
	if got := tail.read(now.Add(3 * time.Second)); len(got) != 0 {
		t.Fatalf("expected 0 pulls after settling on previously seen file, got %d", len(got))
	}
}

func TestCombatLogSyncerUploadsGzippedPullAndRetriesTransient503(t *testing.T) {
	var attempts atomic.Int32
	var receivedText string
	var gotFileHeader string

	client := handlerClient(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Content-Encoding") != "gzip" {
			http.Error(w, "expected gzip", http.StatusBadRequest)
			return
		}
		gotFileHeader = r.Header.Get("X-Thott-Log-File")
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			http.Error(w, "bad gzip", http.StatusBadRequest)
			return
		}
		raw, _ := io.ReadAll(gz)
		gz.Close()
		receivedText = string(raw)

		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		kill := true
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"saved": []map[string]any{
				{
					"id":          "f_abc123456789",
					"url":         "https://thott.bot/logs?id=f_abc123456789",
					"bossName":    "Mekgineer Thermaplugg",
					"zoneName":    "Gnomeregan",
					"kill":        kill,
					"durationSec": 29.0,
					"playerCount": 5,
				},
			},
		})
	})

	acc := &accountStore{
		token: &accountToken{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour).Unix(),
		},
	}
	c := newCombatLogSyncer(acc, nil)
	c.endpoint = "https://mcp.thott.bot/sync/logs"
	c.client = client

	rawPull := sampleCombatPullLines("Mekgineer Thermaplugg", 16)
	c.enqueue(combatPull{fileName: "WoWCombatLog-121926.txt", raw: []byte(rawPull)})

	// First attempt hits 503 -> stays queued for retry.
	c.uploadNext(context.Background())
	if attempts.Load() != 1 {
		t.Fatalf("expected 1 attempt, got %d", attempts.Load())
	}
	c.mu.Lock()
	qLen := len(c.queue)
	c.mu.Unlock()
	if qLen != 1 {
		t.Fatalf("expected pull to remain queued after 503, got %d", qLen)
	}

	// Second attempt succeeds -> clears queue and updates lastPull summary.
	c.uploadNext(context.Background())
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts, got %d", attempts.Load())
	}
	if gotFileHeader != "WoWCombatLog-121926.txt" {
		t.Fatalf("expected X-Thott-Log-File header, got %q", gotFileHeader)
	}
	if !strings.Contains(receivedText, "Mekgineer Thermaplugg") {
		t.Fatalf("uploaded pull content mismatch")
	}
	last, count, errStr := c.status()
	if count != 1 || errStr != "" || last == nil || last.ID != "f_abc123456789" {
		t.Fatalf("unexpected status after upload: last=%+v count=%d err=%q", last, count, errStr)
	}
}

func TestCombatLogSyncerInFlightEvictionPreservesInFlightAndMatchesIDOnPop(t *testing.T) {
	inFlightEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var mu sync.Mutex
	var uploadedFiles []string

	client := handlerClient(func(w http.ResponseWriter, r *http.Request) {
		name := r.Header.Get("X-Thott-Log-File")
		if name == "pull-1.txt" {
			close(inFlightEntered)
			<-releaseFirst
		}
		mu.Lock()
		uploadedFiles = append(uploadedFiles, name)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"saved": []map[string]any{
				{"id": "f_" + name, "url": "https://thott.bot/logs?id=f_" + name, "bossName": name, "durationSec": 30, "playerCount": 5},
			},
		})
	})

	acc := &accountStore{
		token: &accountToken{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour).Unix(),
		},
	}
	c := newCombatLogSyncer(acc, nil)
	c.client = client
	c.maxQueue = 3

	c.enqueue(combatPull{fileName: "pull-1.txt", raw: []byte(sampleCombatPullLines("Boss 1", 16))})
	c.enqueue(combatPull{fileName: "pull-2.txt", raw: []byte(sampleCombatPullLines("Boss 2", 16))})
	c.enqueue(combatPull{fileName: "pull-3.txt", raw: []byte(sampleCombatPullLines("Boss 3", 16))})

	done := make(chan struct{})
	go func() {
		c.uploadNext(context.Background())
		close(done)
	}()

	<-inFlightEntered
	// Enqueue while pull-1 is in flight and queue is full: must evict pull-2 (queue[1]), never pull-1 (queue[0]).
	c.enqueue(combatPull{fileName: "pull-4.txt", raw: []byte(sampleCombatPullLines("Boss 4", 16))})

	c.mu.Lock()
	var queuedNames []string
	for _, q := range c.queue {
		queuedNames = append(queuedNames, q.fileName)
	}
	c.mu.Unlock()
	if strings.Join(queuedNames, ",") != "pull-1.txt,pull-3.txt,pull-4.txt" {
		t.Fatalf("expected queue [pull-1, pull-3, pull-4], got %v", queuedNames)
	}

	close(releaseFirst)
	<-done

	// Upload remaining two pulls and verify neither pull-3 nor pull-4 was lost.
	c.uploadNext(context.Background())
	c.uploadNext(context.Background())

	mu.Lock()
	got := strings.Join(uploadedFiles, ",")
	mu.Unlock()
	if got != "pull-1.txt,pull-3.txt,pull-4.txt" {
		t.Fatalf("expected uploads pull-1,pull-3,pull-4, got %q", got)
	}
}

func TestCombatLogTailEmptyFolderStartsFirstFileAtZeroAndSurvivesMidFightReload(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	tail := &combatLogTail{logsDir: logsDir}

	// Empty Logs/ on first scan initializes watcher without marking a file placed.
	if got := tail.read(now); len(got) != 0 {
		t.Fatalf("expected 0 pulls on empty Logs/, got %d", len(got))
	}

	// Brand-new file appears with a mid-fight /reload (same zone ID 90, newer timestamp).
	first := filepath.Join(logsDir, "WoWCombatLog-121926_200100.txt")
	var b strings.Builder
	b.WriteString("12/19/2026 20:01:00.000-6  COMBAT_LOG_VERSION,22,ADVANCED_LOG_ENABLED,1,BUILD_VERSION,1.60.1,PROJECT_ID,2\n")
	b.WriteString("12/19/2026 20:01:00.100-6  ZONE_CHANGE,90,\"Gnomeregan\",1\n")
	b.WriteString("12/19/2026 20:01:01.000-6  ENCOUNTER_START,2772,\"Mekgineer Thermaplugg\",1,5,90\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&b, "12/19/2026 20:01:%02d.100-6  SPELL_DAMAGE,Player-1-00000001,\"Nocc-Forever\",0x514,0x0,Creature-0-1-90-0-7800-00000001,\"Mekgineer Thermaplugg\",0x10a48,0x0,78,\"Heroic Strike\",0x1,450\n", 2+i)
	}
	// Simulated /reload mid-fight repeats COMBAT_LOG_VERSION and ZONE_CHANGE with same zone ID 90.
	b.WriteString("12/19/2026 20:01:15.000-6  COMBAT_LOG_VERSION,22,ADVANCED_LOG_ENABLED,1,BUILD_VERSION,1.60.1,PROJECT_ID,2\n")
	b.WriteString("12/19/2026 20:01:15.100-6  ZONE_CHANGE,90,\"Gnomeregan\",1\n")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&b, "12/19/2026 20:01:%02d.100-6  SPELL_DAMAGE,Player-1-00000001,\"Nocc-Forever\",0x514,0x0,Creature-0-1-90-0-7800-00000001,\"Mekgineer Thermaplugg\",0x10a48,0x0,78,\"Heroic Strike\",0x1,500\n", 16+i)
	}
	b.WriteString("12/19/2026 20:01:30.000-6  ENCOUNTER_END,2772,\"Mekgineer Thermaplugg\",1,5,1,29000\n")
	if err := os.WriteFile(first, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	tail.read(now.Add(1 * time.Second))
	pulls := tail.read(now.Add(2 * time.Second))
	if len(pulls) != 1 {
		t.Fatalf("expected 1 unbroken pull across /reload from fresh Logs/, got %d", len(pulls))
	}
	if !strings.Contains(string(pulls[0].raw), "ENCOUNTER_END") {
		t.Fatalf("expected pull to contain ENCOUNTER_END after mid-fight /reload")
	}
}

func TestCombatLogSyncerDropsLogLimitReachedWithoutInfiniteRetry(t *testing.T) {
	client := handlerClient(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"LOG_LIMIT_REACHED"}`))
	})

	acc := &accountStore{
		token: &accountToken{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour).Unix(),
		},
	}
	c := newCombatLogSyncer(acc, nil)
	c.endpoint = "https://mcp.thott.bot/sync/logs"
	c.client = client
	c.enqueue(combatPull{fileName: "WoWCombatLog.txt", raw: []byte(sampleCombatPullLines("Onyxia", 16))})

	c.uploadNext(context.Background())

	c.mu.Lock()
	qLen := len(c.queue)
	c.mu.Unlock()
	if qLen != 0 {
		t.Fatalf("expected LOG_LIMIT_REACHED to drop head instead of retrying forever, queue=%d", qLen)
	}
	_, _, errStr := c.status()
	if !strings.Contains(errStr, "limit reached") {
		t.Fatalf("expected limit-reached error message, got %q", errStr)
	}
}

func TestMeasureCombatLogDirReadOnlyAndFiltersFiles(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	logA := filepath.Join(logsDir, "WoWCombatLog.txt")
	logB := filepath.Join(logsDir, "WoWCombatLog-121926_200000.txt")
	otherFile := filepath.Join(logsDir, "WoWChatLog.txt")
	nonTxt := filepath.Join(logsDir, "WoWCombatLog-121926.bak")
	subDir := filepath.Join(logsDir, "WoWCombatLog-sub.txt")

	dataA := []byte("combat log alpha\n")
	dataB := []byte("combat log beta with more bytes\n")
	if err := os.WriteFile(logA, dataA, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logB, dataB, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherFile, []byte("chat log should be ignored"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nonTxt, []byte("backup should be ignored"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Symlink named like a combat log must never be followed or counted.
	outside := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(outside, []byte("outside secret bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outside, filepath.Join(logsDir, "WoWCombatLog-link.txt"))

	gotBytes, gotCount := measureCombatLogDir(logsDir)
	wantBytes := int64(len(dataA) + len(dataB))
	if gotBytes != wantBytes || gotCount != 2 {
		t.Fatalf("measureCombatLogDir = (%d, %d), want (%d, 2)", gotBytes, gotCount, wantBytes)
	}

	// Verify read-only: files remain completely intact and unmodified.
	if rawA, err := os.ReadFile(logA); err != nil || string(rawA) != string(dataA) {
		t.Fatalf("logA modified or missing: err=%v content=%q", err, string(rawA))
	}
	if rawB, err := os.ReadFile(logB); err != nil || string(rawB) != string(dataB) {
		t.Fatalf("logB modified or missing: err=%v content=%q", err, string(rawB))
	}

	// Missing directory returns zeros gracefully.
	if b, c := measureCombatLogDir(filepath.Join(dir, "DoesNotExist")); b != 0 || c != 0 {
		t.Fatalf("missing dir = (%d, %d), want (0, 0)", b, c)
	}
}

func TestCombatLogSyncDefaultsOffAndOnlyExposesDirStatsWhenEnabled(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("12/19/2026 20:00:00.000-6  COMBAT_LOG_VERSION,22\n")
	if err := os.WriteFile(filepath.Join(logsDir, "WoWCombatLog.txt"), payload, 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	acc := &accountStore{}
	c := newCombatLogSyncer(acc, nil)
	c.now = func() time.Time { return now }
	a := &app{wowDir: dir, account: acc, combatLogs: c}

	// Default when CombatLogSync is nil must be off (opt-in).
	if a.combatLogEnabled() {
		t.Fatal("expected combatLogEnabled() to default to false when unset")
	}
	c.refreshDirStats(dir, true)
	st := a.uiStatus()
	if st.CombatLogSync || st.CombatLogDirBytes != 0 || st.CombatLogFileCount != 0 {
		t.Fatalf("expected disabled status to omit dir stats, got sync=%v bytes=%d count=%d", st.CombatLogSync, st.CombatLogDirBytes, st.CombatLogFileCount)
	}

	// Opted in while signed out must still omit dir stats.
	on := true
	a.settings.CombatLogSync = &on
	if !a.combatLogEnabled() {
		t.Fatal("expected combatLogEnabled() to be true when enabled")
	}
	st = a.uiStatus()
	if !st.CombatLogSync || st.CombatLogDirBytes != 0 || st.CombatLogFileCount != 0 {
		t.Fatalf("expected signed-out status to omit dir stats, got sync=%v bytes=%d count=%d", st.CombatLogSync, st.CombatLogDirBytes, st.CombatLogFileCount)
	}

	// Once signed in and opted in, uiStatus exposes the read-only folder size and count.
	acc.mu.Lock()
	acc.token = &accountToken{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	acc.mu.Unlock()
	st = a.uiStatus()
	if !st.CombatLogSync || st.CombatLogDirBytes != int64(len(payload)) || st.CombatLogFileCount != 1 {
		t.Fatalf("expected enabled signed-in status to report dir stats, got sync=%v bytes=%d count=%d", st.CombatLogSync, st.CombatLogDirBytes, st.CombatLogFileCount)
	}

	// Respects 10-minute refresh throttle unless forced.
	if err := os.WriteFile(filepath.Join(logsDir, "WoWCombatLog-2.txt"), payload, 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	c.refreshDirStats(dir, false)
	if b, cnt := c.dirStats(); cnt != 1 || b != int64(len(payload)) {
		t.Fatalf("expected cached stats before 10m interval, got (%d, %d)", b, cnt)
	}
	now = now.Add(6 * time.Minute)
	c.refreshDirStats(dir, false)
	if b, cnt := c.dirStats(); cnt != 2 || b != int64(len(payload)*2) {
		t.Fatalf("expected refreshed stats after 10m interval, got (%d, %d)", b, cnt)
	}
}

func TestWriteCombatLogConfigAndInstallPreservation(t *testing.T) {
	wow := t.TempDir()
	if _, err := installFor(wow, false); err != nil {
		t.Fatal(err)
	}
	if err := writeCombatLogConfig(wow, true); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(addOnsDir(wow), "thott-bot-chat", "CombatLogConfig.lua")
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "thott_bot_auto_combat_log = true") {
		t.Fatalf("expected true config, got %q", string(data))
	}
	if installNeededFor(wow, false) {
		t.Fatal("updating CombatLogConfig.lua should not mark addon outdated")
	}
	// Simulate an addon version upgrade and confirm CombatLogConfig.lua is preserved.
	tocPath := filepath.Join(addOnsDir(wow), "thott-bot-chat", "thott-bot-chat.toc")
	if err := os.WriteFile(tocPath, []byte("## Version: 0.0.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := installFor(wow, false); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), "thott_bot_auto_combat_log = true") {
		t.Fatalf("expected upgrade to preserve true config, got %q", string(after))
	}
	if err := writeCombatLogConfig(wow, false); err != nil {
		t.Fatal(err)
	}
	offData, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(offData), "thott_bot_auto_combat_log = false") {
		t.Fatalf("expected false config, got %q", string(offData))
	}
}

func TestCombatLogSlicerZoneFallbackMapClearInactivityAndOverflowReset(t *testing.T) {
	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	var s combatLogSlicer

	// Start without prior ZONE_CHANGE: activeZoneID falls back to ENCOUNTER_START field 5 (instanceId=409),
	// even when the quoted boss name contains a comma.
	s.feedLine([]byte(`12/19/2026 20:00:01.000-6  ENCOUNTER_START,663,"Lucifron, Flamewaker",9,40,409`), "WoWCombatLog.txt", now)
	if s.activeZoneID != "409" {
		t.Fatalf("expected activeZoneID fallback 409, got %q", s.activeZoneID)
	}
	for i := 0; i < 16; i++ {
		s.feedLine([]byte(fmt.Sprintf(`12/19/2026 20:00:%02d.000-6  SPELL_DAMAGE,Player-1-1,"Tank",0x514,0x0,Creature-0-1-409-0-12118-1,"Lucifron",0x10a48,0x0,78,"Heroic Strike",0x1,400`, 2+i)), "WoWCombatLog.txt", now)
	}
	// Same zone ID on /reload does not close the pull; different zone ID closes it and clears headerMap.
	s.feedLine([]byte(`12/19/2026 20:00:18.000-6  MAP_CHANGE,1446,"Molten Core",1,2,3,4`), "WoWCombatLog.txt", now)
	if got := s.feedLine([]byte(`12/19/2026 20:00:19.000-6  ZONE_CHANGE,409,"Molten Core",9`), "WoWCombatLog.txt", now); len(got) != 0 {
		t.Fatalf("same-zone ZONE_CHANGE should not close pull, got %d", len(got))
	}
	if len(s.headerMap) == 0 {
		t.Fatalf("same-zone ZONE_CHANGE should preserve headerMap")
	}
	got := s.feedLine([]byte(`12/19/2026 20:00:20.000-6  ZONE_CHANGE,469,"Blackwing Lair",9`), "WoWCombatLog.txt", now)
	if len(got) != 1 {
		t.Fatalf("cross-zone ZONE_CHANGE should emit open pull, got %d", len(got))
	}
	if len(s.headerMap) != 0 {
		t.Fatalf("cross-zone ZONE_CHANGE should clear headerMap, got %q", string(s.headerMap))
	}

	// 120s inactivity flush without ENCOUNTER_END (matches parser ENCOUNTER_GAP_MS).
	s.feedLine([]byte(`12/19/2026 20:01:00.000-6  ENCOUNTER_START,610,"Razorgore",9,40,469`), "WoWCombatLog.txt", now)
	for i := 0; i < 15; i++ {
		s.feedLine([]byte(fmt.Sprintf(`12/19/2026 20:01:%02d.000-6  SPELL_DAMAGE,Player-1-1,"Tank",0x514,0x0,Creature-0-1-469-0-12435-1,"Razorgore",0x10a48,0x0,78,"Heroic Strike",0x1,400`, 1+i)), "WoWCombatLog.txt", now.Add(time.Duration(i)*time.Second))
	}
	lastAct := now.Add(14 * time.Second)
	if _, ok := s.tick("WoWCombatLog.txt", lastAct.Add(119*time.Second)); ok {
		t.Fatal("should not flush before 120s inactivity")
	}
	p, ok := s.tick("WoWCombatLog.txt", lastAct.Add(120*time.Second))
	if !ok || !strings.Contains(string(p.raw), "Razorgore") {
		t.Fatalf("expected 120s inactivity flush to emit Razorgore pull")
	}
	if s.active.Cap() != 0 {
		t.Fatalf("expected emit to release active buffer backing array, cap=%d", s.active.Cap())
	}

	// Overflow + ENCOUNTER_END cleanly resets pull state and releases buffer.
	s.feedLine([]byte(`12/19/2026 20:05:00.000-6  ENCOUNTER_START,611,"Vaelastrasz",9,40,469`), "WoWCombatLog.txt", now)
	s.overflow = true
	var big bytes.Buffer
	big.Grow(1024)
	s.active = big
	s.feedLine([]byte(`12/19/2026 20:06:00.000-6  ENCOUNTER_END,611,"Vaelastrasz",9,40,0,60000`), "WoWCombatLog.txt", now)
	if s.inPull || s.overflow || s.active.Cap() != 0 {
		t.Fatalf("expected ENCOUNTER_END on overflow to reset pull cleanly: inPull=%v overflow=%v cap=%d", s.inPull, s.overflow, s.active.Cap())
	}
}

func TestCombatLogSlicerTailTimestampGatingAnd512Cap(t *testing.T) {
	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	var s combatLogSlicer

	s.feedLine([]byte(`12/19/2026 20:00:01.000-6  ENCOUNTER_START,709,"Onyxia",9,40,249`), "WoWCombatLog.txt", now)
	for i := 0; i < 16; i++ {
		s.feedLine([]byte(fmt.Sprintf(`12/19/2026 20:00:%02d.000-6  SPELL_DAMAGE,Player-1-1,"Tank",0x514,0x0,Creature-0-1-249-0-10184-1,"Onyxia",0x10a48,0x0,78,"Heroic Strike",0x1,400`, 2+i)), "WoWCombatLog.txt", now)
	}
	s.feedLine([]byte(`12/19/2026 20:00:30.000-6  ENCOUNTER_END,709,"Onyxia",9,40,0,29000`), "WoWCombatLog.txt", now)

	// 120 post-ENCOUNTER_END death/aura lines within +200ms must all be kept.
	for i := 0; i < 120; i++ {
		line := fmt.Sprintf(`12/19/2026 20:00:30.%03d-6  UNIT_DIED,0000000000000000,nil,0x80000000,0x80000000,Player-1-%08d,"Raider%d",0x514,0x0`, 10+i, i+1, i+1)
		if got := s.feedLine([]byte(line), "WoWCombatLog.txt", now); len(got) != 0 {
			t.Fatalf("unexpected early emit at tail line %d", i)
		}
	}

	// Next line at +501ms (20:00:30.501) emits the pull immediately and is excluded from the pull.
	got := s.feedLine([]byte(`12/19/2026 20:00:30.501-6  SPELL_AURA_REMOVED,Player-1-1,"PostFight",0x514,0x0,Player-1-1,"PostFight",0x514,0x0,1459,"Arcane Intellect",0x40,BUFF`), "WoWCombatLog.txt", now)
	if len(got) != 1 {
		t.Fatalf("expected timestamp-gated emit at +501ms, got %d", len(got))
	}
	text := string(got[0].raw)
	if !strings.Contains(text, "Raider120") {
		t.Fatalf("expected 120th tail line to be preserved")
	}
	if strings.Contains(text, "PostFight") {
		t.Fatalf("expected +501ms line to be excluded from emitted pull")
	}

	// Safety cap of 512 lines within +500ms stops unbounded tail accumulation.
	s.feedLine([]byte(`12/19/2026 20:02:01.000-6  ENCOUNTER_START,709,"Onyxia",9,40,249`), "WoWCombatLog.txt", now)
	for i := 0; i < 16; i++ {
		s.feedLine([]byte(fmt.Sprintf(`12/19/2026 20:02:%02d.000-6  SPELL_DAMAGE,Player-1-1,"Tank",0x514,0x0,Creature-0-1-249-0-10184-1,"Onyxia",0x10a48,0x0,78,"Heroic Strike",0x1,400`, 2+i)), "WoWCombatLog.txt", now)
	}
	s.feedLine([]byte(`12/19/2026 20:02:30.000-6  ENCOUNTER_END,709,"Onyxia",9,40,0,29000`), "WoWCombatLog.txt", now)
	emittedAt := -1
	for i := 1; i <= 600; i++ {
		line := fmt.Sprintf(`12/19/2026 20:02:30.050-6  UNIT_DIED,0000000000000000,nil,0x80000000,0x80000000,Player-1-%08d,"Cap%d",0x514,0x0`, i, i)
		if out := s.feedLine([]byte(line), "WoWCombatLog.txt", now); len(out) == 1 {
			emittedAt = i
			break
		}
	}
	if emittedAt != combatLogMaxTailLines {
		t.Fatalf("expected tail cap emit at %d lines, got %d", combatLogMaxTailLines, emittedAt)
	}
}

func TestCombatLogProbeInitialHeadersDropsStaleZoneOnLargeFile(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(logsDir, "WoWCombatLog-large.txt")
	f, err := os.Create(logFile)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("12/19/2026 14:00:00.000-6  COMBAT_LOG_VERSION,22,ADVANCED_LOG_ENABLED,1,BUILD_VERSION,1.60.1,PROJECT_ID,2\n")
	_, _ = f.WriteString("12/19/2026 14:00:00.100-6  ZONE_CHANGE,90,\"Stale Gnomeregan\",1\n")
	_, _ = f.WriteString("12/19/2026 14:00:00.200-6  MAP_CHANGE,1446,\"Stale Map\",1,2,3,4\n")
	// Pad past combatLogTailHeaderProbe (4 MiB) with non-header filler lines.
	filler := strings.Repeat("12/19/2026 18:00:00.000-6  SWING_DAMAGE,Player-1-1,\"Nocc\",0x514,0x0,Creature-0-1-409-0-1-1,\"Trash\",0x10a48,0x0,100\n", 45000)
	_, _ = f.WriteString(filler)
	f.Close()

	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	tail := &combatLogTail{logsDir: logsDir}
	tail.read(now)

	f, err = os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(sampleCombatPullLines("Ragnaros", 16))
	f.Close()

	tail.read(now.Add(100 * time.Millisecond))
	pulls := tail.read(now.Add(700 * time.Millisecond))
	if len(pulls) != 1 {
		t.Fatalf("expected 1 pull, got %d", len(pulls))
	}
	text := string(pulls[0].raw)
	if !strings.Contains(text, "COMBAT_LOG_VERSION,22") {
		t.Fatalf("expected COMBAT_LOG_VERSION from byte 0 to be preserved")
	}
	if strings.Contains(text, "Stale Gnomeregan") || strings.Contains(text, "Stale Map") {
		t.Fatalf("expected stale byte-0 ZONE_CHANGE/MAP_CHANGE to be dropped on >4 MiB file:\n%s", text[:min(len(text), 400)])
	}
}

func TestCombatLogSlicerStripsUTF8BOMAndCountsCombatLinesOnly(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	tail := &combatLogTail{logsDir: logsDir}
	tail.read(now)

	// Pull with UTF-8 BOM and 14 combat lines (+ 3 headers + ENCOUNTER_START + ENCOUNTER_END = 19 total lines): must NOT emit.
	logFile := filepath.Join(logsDir, "WoWCombatLog-bom.txt")
	var b strings.Builder
	b.Write(utf8BOM)
	b.WriteString("12/19/2026 20:00:00.000-6  COMBAT_LOG_VERSION,22\n")
	b.WriteString("12/19/2026 20:00:00.100-6  ZONE_CHANGE,90,\"Gnomeregan\",1\n")
	b.WriteString("12/19/2026 20:00:00.200-6  MAP_CHANGE,1446,\"Gnomeregan\",1,2,3,4\n")
	b.WriteString("12/19/2026 20:00:01.000-6  ENCOUNTER_START,2772,\"Short Pull\",1,5,90\n")
	for i := 0; i < 14; i++ {
		fmt.Fprintf(&b, "12/19/2026 20:00:%02d.000-6  SPELL_DAMAGE,Player-1-1,\"Tank\",0x514,0x0,Creature-0-1-90-0-1-1,\"Short Pull\",0x10a48,0x0,78,\"Heroic Strike\",0x1,100\n", 2+i)
	}
	b.WriteString("12/19/2026 20:00:20.000-6  ENCOUNTER_END,2772,\"Short Pull\",1,5,0,19000\n")
	if err := os.WriteFile(logFile, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	tail.read(now.Add(100 * time.Millisecond))
	if got := tail.read(now.Add(700 * time.Millisecond)); len(got) != 0 {
		t.Fatalf("expected 14-combat-line pull to be skipped, got %d", len(got))
	}

	// Pull with 15 combat lines must emit cleanly with BOM-stripped COMBAT_LOG_VERSION.
	f, err := os.OpenFile(logFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	var b2 strings.Builder
	b2.WriteString("12/19/2026 20:01:01.000-6  ENCOUNTER_START,2772,\"Valid Pull\",1,5,90\n")
	for i := 0; i < 15; i++ {
		fmt.Fprintf(&b2, "12/19/2026 20:01:%02d.000-6  SPELL_DAMAGE,Player-1-1,\"Tank\",0x514,0x0,Creature-0-1-90-0-1-1,\"Valid Pull\",0x10a48,0x0,78,\"Heroic Strike\",0x1,100\n", 2+i)
	}
	b2.WriteString("12/19/2026 20:01:20.000-6  ENCOUNTER_END,2772,\"Valid Pull\",1,5,1,19000\n")
	_, _ = f.WriteString(b2.String())
	f.Close()

	tail.read(now.Add(800 * time.Millisecond))
	pulls := tail.read(now.Add(1400 * time.Millisecond))
	if len(pulls) != 1 {
		t.Fatalf("expected 15-combat-line pull to emit, got %d", len(pulls))
	}
	if strings.HasPrefix(string(pulls[0].raw), string(utf8BOM)) {
		t.Fatalf("expected UTF-8 BOM to be stripped from headers")
	}
	if !strings.Contains(string(pulls[0].raw), "COMBAT_LOG_VERSION,22") {
		t.Fatalf("expected BOM-prefixed COMBAT_LOG_VERSION to be recognized")
	}
}

func TestCombatLogTailRecoversFromPersistentNulBytesAfterGraceWindow(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	tail := &combatLogTail{logsDir: logsDir}
	tail.read(now)

	logFile := filepath.Join(logsDir, "WoWCombatLog-nul.txt")
	var content []byte
	content = append(content, []byte("12/19/2026 20:00:00.000-6  COMBAT_LOG_VERSION,22\n")...)
	content = append(content, 0, 0, 0, 0)
	content = append(content, []byte(sampleCombatPullLines("After Nul", 16))...)
	if err := os.WriteFile(logFile, content, 0o644); err != nil {
		t.Fatal(err)
	}

	// First poll pauses at NUL; poll at +1s still waits inside the 2s grace window.
	if got := tail.read(now.Add(100 * time.Millisecond)); len(got) != 0 {
		t.Fatalf("expected pause at NUL on first poll, got %d", len(got))
	}
	if got := tail.read(now.Add(1100 * time.Millisecond)); len(got) != 0 {
		t.Fatalf("expected pause inside 2s NUL grace window, got %d", len(got))
	}

	// At +2.1s, tailer advances past persistent NUL bytes and captures the pull.
	tail.read(now.Add(2200 * time.Millisecond))
	pulls := tail.read(now.Add(2800 * time.Millisecond))
	if len(pulls) != 1 || !strings.Contains(string(pulls[0].raw), "After Nul") {
		t.Fatalf("expected tailer to recover after 2s NUL grace and capture pull, got %d", len(pulls))
	}
}

func TestCombatLogSyncerPersistsPendingQueueAcrossRestartAndClearsOnDisable(t *testing.T) {
	pendingDir := t.TempDir()
	// Plant stale pending + atomic temp files to verify setPendingDir(dir, false) cleans them.
	stalePending := filepath.Join(pendingDir, "00000000000000000000-000000.gz")
	staleTemp := filepath.Join(pendingDir, ".00000000000000000000-000000.gz-12345")
	if err := os.WriteFile(stalePending, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleTemp, []byte("temp"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	c1 := newCombatLogSyncer(nil, nil)
	c1.now = func() time.Time {
		now = now.Add(time.Millisecond)
		return now
	}
	c1.setPendingDir(pendingDir, false)
	if _, err := os.Stat(stalePending); !os.IsNotExist(err) {
		t.Fatalf("expected setPendingDir(dir, false) to remove stale pending .gz")
	}
	if _, err := os.Stat(staleTemp); !os.IsNotExist(err) {
		t.Fatalf("expected setPendingDir(dir, false) to remove stale atomic temp file")
	}

	c1.enqueue(combatPull{fileName: "WoWCombatLog-a.txt", raw: []byte(sampleCombatPullLines("Boss A", 16))})
	c1.enqueue(combatPull{fileName: "WoWCombatLog-b.txt", raw: []byte(sampleCombatPullLines("Boss B", 16))})
	// Plant a corrupt .gz file after enqueue to confirm loadPending cleans it up without crashing.
	corruptPath := filepath.Join(pendingDir, "00000000000000000001-000001.gz")
	if err := os.WriteFile(corruptPath, []byte("not-a-gzip"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Simulate app restart: new syncer loads persisted .gz files in FIFO order and deletes corrupt file.
	var uploaded []string
	client := handlerClient(func(w http.ResponseWriter, r *http.Request) {
		uploaded = append(uploaded, r.Header.Get("X-Thott-Log-File"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"saved": []map[string]any{
				{"id": "f_ok", "url": "https://thott.bot/logs?id=f_ok", "bossName": "Boss", "durationSec": 25, "playerCount": 5},
			},
		})
	})
	acc := &accountStore{token: &accountToken{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	c2 := newCombatLogSyncer(acc, nil)
	c2.client = client
	c2.setPendingDir(pendingDir, true)

	if _, err := os.Stat(corruptPath); !os.IsNotExist(err) {
		t.Fatalf("expected corrupt pending file to be removed on load")
	}

	c2.uploadNext(context.Background())
	if len(uploaded) != 1 || uploaded[0] != "WoWCombatLog-a.txt" {
		t.Fatalf("expected first persisted upload WoWCombatLog-a.txt, got %v", uploaded)
	}
	// Remaining 1 file on disk before clearPending.
	entries, _ := os.ReadDir(pendingDir)
	if len(entries) != 1 {
		t.Fatalf("expected 1 remaining persisted pull on disk, got %d", len(entries))
	}

	// Disabling / signing out clears remaining pending files from disk.
	c2.clearPending()
	entries, _ = os.ReadDir(pendingDir)
	if len(entries) != 0 {
		t.Fatalf("expected clearPending to remove all persisted files, got %d", len(entries))
	}
}

func TestCombatLogReconcileFailedConfigWriteRetriesAndReloadClearsCorrectly(t *testing.T) {
	wow := t.TempDir()
	if _, err := installFor(wow, false); err != nil {
		t.Fatal(err)
	}
	addonDir := filepath.Join(addOnsDir(wow), "thott-bot-chat")
	acc := &accountStore{token: &accountToken{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	on := true
	off := false

	a := &app{
		wowDir:   wow,
		running:  true,
		account:  acc,
		settings: settings{CombatLogSync: &off},
	}
	a.combatLogs = newCombatLogSyncer(acc, nil)
	a.combatLogs.onUploaded = a.clearCombatLogReload
	a.combatLogs.onLogVersion = a.clearCombatLogReload
	a.reconcileCombatLog(wow, false)
	a.onWowStartedCombatLog(wow)

	// Replace CombatLogConfig.lua with a directory so writeCombatLogConfig fails on Unix and Windows alike.
	cfgPath := filepath.Join(addonDir, "CombatLogConfig.lua")
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cfgPath, 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(cfgPath)

	a.mu.Lock()
	a.settings.CombatLogSync = &on
	a.mu.Unlock()
	a.reconcileCombatLog(wow, true)

	// Failed write must NOT commit combatLogCfgActive or show false /reload prompt.
	a.mu.Lock()
	cfgActive, reload := a.combatLogCfgActive, a.combatLogReload
	a.mu.Unlock()
	if cfgActive || reload {
		t.Fatalf("failed write should not commit cfgActive or combatLogReload: cfgActive=%v reload=%v", cfgActive, reload)
	}

	// Remove blocking directory -> next reconcile retries and succeeds.
	if err := os.Remove(cfgPath); err != nil {
		t.Fatal(err)
	}
	a.reconcileCombatLog(wow, true)
	a.mu.Lock()
	cfgActive, reload = a.combatLogCfgActive, a.combatLogReload
	a.mu.Unlock()
	if !cfgActive || !reload {
		t.Fatalf("retry after unblocking should commit cfgActive and set combatLogReload: cfgActive=%v reload=%v", cfgActive, reload)
	}

	// Returning to the state WoW started with (false) clears combatLogReload immediately.
	a.mu.Lock()
	a.settings.CombatLogSync = &off
	a.mu.Unlock()
	a.reconcileCombatLog(wow, true)
	a.mu.Lock()
	reload = a.combatLogReload
	a.mu.Unlock()
	if reload {
		t.Fatalf("returning toggle to WoW start state should clear combatLogReload")
	}

	// Re-enabling sets combatLogReload=true; seeing a new COMBAT_LOG_VERSION clears it.
	a.mu.Lock()
	a.settings.CombatLogSync = &on
	a.mu.Unlock()
	a.reconcileCombatLog(wow, true)
	a.mu.Lock()
	reload = a.combatLogReload
	a.mu.Unlock()
	if !reload {
		t.Fatalf("expected combatLogReload=true after re-enabling while running")
	}

	var slicer combatLogSlicer
	slicer.onLogVersion = a.clearCombatLogReload
	slicer.feedLine([]byte("12/19/2026 20:05:00.000-6  COMBAT_LOG_VERSION,22"), "WoWCombatLog.txt", time.Now())
	a.mu.Lock()
	reload = a.combatLogReload
	a.mu.Unlock()
	if reload {
		t.Fatalf("expected new COMBAT_LOG_VERSION line to clear combatLogReload")
	}

	// Uploading a combat log pull also clears combatLogReload.
	a.mu.Lock()
	a.combatLogReload = true
	a.mu.Unlock()
	a.combatLogs.client = handlerClient(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"saved": []map[string]any{
				{"id": "f_up", "url": "https://thott.bot/logs?id=f_up", "bossName": "Onyxia", "durationSec": 40, "playerCount": 40},
			},
		})
	})
	a.combatLogs.enqueue(combatPull{fileName: "WoWCombatLog.txt", raw: []byte(sampleCombatPullLines("Onyxia", 16))})
	a.combatLogs.uploadNext(context.Background())
	a.mu.Lock()
	reload = a.combatLogReload
	a.mu.Unlock()
	if reload {
		t.Fatalf("expected successful pull upload to clear combatLogReload")
	}

	// Stop watcher cleanly before exiting test.
	a.stopCombatLogWatcher(false)
}

func TestCombatLogAfterSignInReconcilesAndConcurrentTransitionsAreRaceFree(t *testing.T) {
	wow := t.TempDir()
	if _, err := installFor(wow, false); err != nil {
		t.Fatal(err)
	}
	on := true
	acc := &accountStore{}
	a := &app{
		wowDir:   wow,
		running:  false,
		account:  acc,
		settings: settings{CombatLogSync: &on},
	}
	a.combatLogs = newCombatLogSyncer(acc, nil)
	a.reconcileCombatLog(wow, false)

	// Signed out -> CombatLogConfig.lua must be false.
	cfgPath := filepath.Join(addOnsDir(wow), "thott-bot-chat", "CombatLogConfig.lua")
	data, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(data), "thott_bot_auto_combat_log = false") {
		t.Fatalf("expected false config while signed out, got %q", string(data))
	}

	// Sign in and call afterSignIn -> immediately writes true.
	acc.mu.Lock()
	acc.token = &accountToken{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	acc.mu.Unlock()
	a.afterSignIn()

	data, _ = os.ReadFile(cfgPath)
	if !strings.Contains(string(data), "thott_bot_auto_combat_log = true") {
		t.Fatalf("expected afterSignIn to immediately reconcile CombatLogConfig.lua to true, got %q", string(data))
	}

	// Stress concurrent reconcile, install config sync, and sign-out under -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				a.reconcileCombatLog(wow, false)
			case 1:
				a.syncCombatLogAfterInstall(wow)
			case 2:
				a.syncCombatLog(false, false)
			}
		}(i)
	}
	wg.Wait()
	a.stopCombatLogWatcher(false)
}

func TestCombatLogShutdownStopsLoopBeforeWatcherAndFlushesPull(t *testing.T) {
	wow := t.TempDir()
	logsDir := filepath.Join(wow, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	close(loopDone)

	c := newCombatLogSyncer(nil, nil)
	a := &app{
		ctx:            ctx,
		cancel:         cancel,
		loopDone:       loopDone,
		wowDir:         wow,
		combatLogs:     c,
		combatLogDrain: 100 * time.Millisecond,
	}
	a.startCombatLogWatcher(wow)

	// Write an open pull (no ENCOUNTER_END) to a new combat log file, then shut down.
	logFile := filepath.Join(logsDir, "WoWCombatLog-shutdown.txt")
	var b strings.Builder
	b.WriteString("12/19/2026 20:00:00.000-6  COMBAT_LOG_VERSION,22\n")
	b.WriteString("12/19/2026 20:00:01.000-6  ENCOUNTER_START,2772,\"Shutdown Boss\",1,5,90\n")
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&b, "12/19/2026 20:00:%02d.000-6  SPELL_DAMAGE,Player-1-1,\"Tank\",0x514,0x0,Creature-0-1-90-0-1-1,\"Shutdown Boss\",0x10a48,0x0,78,\"Heroic Strike\",0x1,100\n", 2+i)
	}
	if err := os.WriteFile(logFile, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	a.shutdown()

	// Shutdown cancelled a.ctx FIRST, yet watcher still flushed and enqueued the open pull.
	if !c.hasPending() {
		t.Fatalf("expected shutdown to flush open combat pull into queue")
	}
}

func TestCombatLogSyncerPartialMultiPullRetryAndLimitDrop(t *testing.T) {
	t.Run("retryable 500 or RATE_LIMITED keeps pull and pending file on disk", func(t *testing.T) {
		pendingDir := t.TempDir()
		var attempts atomic.Int32
		var uploadedCount atomic.Int32

		client := handlerClient(func(w http.ResponseWriter, r *http.Request) {
			n := attempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			switch n {
			case 1:
				w.Header().Set("Retry-After", "5")
				w.WriteHeader(http.StatusMultiStatus)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": false,
					"saved": []map[string]any{
						{"id": "f_p1", "url": "https://thott.bot/logs?id=f_p1", "bossName": "Lucifron", "durationSec": 45, "playerCount": 40},
					},
					"failed": []map[string]any{
						{"index": 1, "bossName": "Magmadar", "error": "STORAGE_ERROR", "status": 503},
					},
				})
			case 2:
				w.WriteHeader(http.StatusMultiStatus)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":    false,
					"saved": []map[string]any{},
					"failed": []map[string]any{
						{"index": 1, "bossName": "Magmadar", "error": "RATE_LIMITED", "status": 429},
					},
				})
			default:
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"saved": []map[string]any{
						{"id": "f_p2", "url": "https://thott.bot/logs?id=f_p2", "bossName": "Magmadar", "durationSec": 62, "playerCount": 40},
					},
				})
			}
		})

		acc := &accountStore{token: &accountToken{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
		c := newCombatLogSyncer(acc, nil)
		c.client = client
		c.onUploaded = func() { uploadedCount.Add(1) }
		c.setPendingDir(pendingDir, false)
		c.enqueue(combatPull{fileName: "WoWCombatLog.txt", raw: []byte(sampleCombatPullLines("Lucifron", 16) + sampleCombatPullLines("Magmadar", 16))})

		// Attempt 1: partial 503 records saved Lucifron summary, fires onUploaded, schedules retry, keeps file on disk.
		c.uploadNext(context.Background())
		last, _, errStr := c.status()
		if last == nil || last.ID != "f_p1" || errStr != "" {
			t.Fatalf("expected saved summary f_p1 with empty err after partial 503, got last=%+v err=%q", last, errStr)
		}
		if uploadedCount.Load() != 1 {
			t.Fatalf("expected onUploaded once after partial save, got %d", uploadedCount.Load())
		}
		if !c.hasPending() {
			t.Fatalf("expected pull to remain queued after partial 503")
		}
		entries, _ := os.ReadDir(pendingDir)
		if len(entries) != 1 {
			t.Fatalf("expected pending .gz file preserved on disk after partial 503, got %d files", len(entries))
		}

		// Attempt 2: partial RATE_LIMITED also preserves queue + disk file.
		c.uploadNext(context.Background())
		if !c.hasPending() {
			t.Fatalf("expected pull to remain queued after partial RATE_LIMITED")
		}
		entries, _ = os.ReadDir(pendingDir)
		if len(entries) != 1 {
			t.Fatalf("expected pending .gz file preserved on disk after partial RATE_LIMITED, got %d files", len(entries))
		}

		// Attempt 3: succeeds -> pops queue, updates lastPull, deletes pending .gz file.
		c.uploadNext(context.Background())
		if c.hasPending() {
			t.Fatalf("expected queue empty after final success")
		}
		last, _, _ = c.status()
		if last == nil || last.ID != "f_p2" {
			t.Fatalf("expected lastPull f_p2 after retry success, got %+v", last)
		}
		entries, _ = os.ReadDir(pendingDir)
		if len(entries) != 0 {
			t.Fatalf("expected pending .gz file removed after success, got %d files", len(entries))
		}
	})

	t.Run("partial LOG_LIMIT_REACHED records saved pull and drops head with limit error", func(t *testing.T) {
		pendingDir := t.TempDir()
		client := handlerClient(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusMultiStatus)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": false,
				"saved": []map[string]any{
					{"id": "f_saved", "url": "https://thott.bot/logs?id=f_saved", "bossName": "Lucifron", "durationSec": 40, "playerCount": 40},
				},
				"failed": []map[string]any{
					{"index": 1, "bossName": "Magmadar", "error": "LOG_LIMIT_REACHED", "status": 429},
				},
			})
		})

		acc := &accountStore{token: &accountToken{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
		c := newCombatLogSyncer(acc, nil)
		c.client = client
		c.setPendingDir(pendingDir, false)
		c.enqueue(combatPull{fileName: "WoWCombatLog.txt", raw: []byte(sampleCombatPullLines("Lucifron", 16))})

		c.uploadNext(context.Background())
		if c.hasPending() {
			t.Fatalf("expected partial LOG_LIMIT_REACHED to drop head")
		}
		entries, _ := os.ReadDir(pendingDir)
		if len(entries) != 0 {
			t.Fatalf("expected pending .gz file removed on LOG_LIMIT_REACHED drop, got %d", len(entries))
		}
		last, _, errStr := c.status()
		if last == nil || last.ID != "f_saved" {
			t.Fatalf("expected saved summary f_saved to be recorded before drop, got %+v", last)
		}
		if !strings.Contains(errStr, "limit reached") {
			t.Fatalf("expected limit-reached error message, got %q", errStr)
		}
	})
}

func TestCombatLogTailTransientReadHeadErrorDoesNotReplayHistoricalPulls(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(logsDir, "WoWCombatLog.txt")
	initial := "12/19/2026 19:55:00.000-6  COMBAT_LOG_VERSION,22\n" + sampleCombatPullLines("Historical Boss", 16)
	if err := os.WriteFile(logFile, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	tail := &combatLogTail{logsDir: logsDir}
	if got := tail.read(now); len(got) != 0 {
		t.Fatalf("expected 0 pulls on initial EOF seek, got %d", len(got))
	}
	eofOffset := tail.offset

	// Inject a transient non-EOF ReadAt error after the 1s stat cache expires.
	tail.readHead = func(*os.File, []byte) (int, error) {
		return 0, errors.New("transient EIO")
	}
	if got := tail.read(now.Add(2 * time.Second)); len(got) != 0 {
		t.Fatalf("expected 0 pulls during transient readHead error, got %d", len(got))
	}
	if tail.offset != eofOffset {
		t.Fatalf("transient readHead error reset offset from %d to %d", eofOffset, tail.offset)
	}

	// Once transient error clears, historical pulls are never replayed.
	tail.readHead = nil
	if got := tail.read(now.Add(4 * time.Second)); len(got) != 0 {
		t.Fatalf("expected 0 pulls after transient readHead error recovered, got %d", len(got))
	}
}

func TestCombatLogSanitizeGzipNameClamps80BytesAndStripsControlCharsOnEnqueueAndReload(t *testing.T) {
	longDirty := "/weird/path/" + strings.Repeat("a", 95) + "\r\nX-Injected: evil\x00\t.txt"
	got := sanitizeGzipName(longDirty)
	if len(got) != 80 {
		t.Fatalf("expected sanitized name clamped to 80 bytes, got %d (%q)", len(got), got)
	}
	if strings.ContainsAny(got, "\r\n\x00\t/") {
		t.Fatalf("sanitized name retained control/path chars: %q", got)
	}
	if fallback := sanitizeGzipName("\r\n\x00\t"); fallback != "WoWCombatLog.txt" {
		t.Fatalf("expected control-only name to fall back to WoWCombatLog.txt, got %q", fallback)
	}

	// Verify enqueue() and loadPending() both sanitize X-Thott-Log-File headers.
	pendingDir := t.TempDir()
	var seenHeaders []string
	client := handlerClient(func(w http.ResponseWriter, r *http.Request) {
		seenHeaders = append(seenHeaders, r.Header.Get("X-Thott-Log-File"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true,"saved":[]}`))
	})
	acc := &accountStore{token: &accountToken{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	c := newCombatLogSyncer(acc, nil)
	c.client = client
	c.enqueue(combatPull{fileName: "bad\r\nHeader: 1\x00.txt", raw: []byte(sampleCombatPullLines("Onyxia", 16))})
	c.uploadNext(context.Background())

	// Craft a pending .gz file on disk with an unsanitized >80-byte + CRLF gzip header Name.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	gz.Name = "reload\r\nInject: yes_" + strings.Repeat("b", 100) + ".txt"
	_, _ = gz.Write([]byte(sampleCombatPullLines("Onyxia", 16)))
	_ = gz.Close()
	if err := os.WriteFile(filepath.Join(pendingDir, "00000000000000000001-000001.gz"), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	c2 := newCombatLogSyncer(acc, nil)
	c2.client = client
	c2.setPendingDir(pendingDir, true)
	c2.uploadNext(context.Background())

	if len(seenHeaders) != 2 {
		t.Fatalf("expected 2 uploaded headers, got %d", len(seenHeaders))
	}
	for i, h := range seenHeaders {
		if len(h) > 80 || strings.ContainsAny(h, "\r\n\x00\t") {
			t.Fatalf("header[%d] not sanitized/clamped: len=%d val=%q", i, len(h), h)
		}
	}
}

func TestCombatLogTailPrunesDeletedFileFromSeenSoRecreatedFileReadsPull1(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(logsDir, "WoWCombatLog.txt")
	if err := os.WriteFile(logFile, []byte("12/19/2026 19:00:00.000-6  COMBAT_LOG_VERSION,22\n"+sampleCombatPullLines("Old Boss", 16)), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	tail := &combatLogTail{logsDir: logsDir}
	if got := tail.read(now); len(got) != 0 {
		t.Fatalf("expected 0 pulls on startup EOF seek, got %d", len(got))
	}

	// Player deletes WoWCombatLog.txt; next poll prunes it from t.seen.
	if err := os.Remove(logFile); err != nil {
		t.Fatal(err)
	}
	if got := tail.read(now.Add(1 * time.Second)); len(got) != 0 {
		t.Fatalf("expected 0 pulls when log file removed, got %d", len(got))
	}

	// WoW recreates WoWCombatLog.txt with Pull 1; tailer must start at byte 0 and capture it.
	if err := os.WriteFile(logFile, []byte("12/19/2026 20:05:00.000-6  COMBAT_LOG_VERSION,22\n"+sampleCombatPullLines("Recreated Pull 1", 16)), 0o644); err != nil {
		t.Fatal(err)
	}
	tail.read(now.Add(2 * time.Second))
	pulls := tail.read(now.Add(3 * time.Second))
	if len(pulls) != 1 || !strings.Contains(string(pulls[0].raw), "Recreated Pull 1") {
		t.Fatalf("expected recreated WoWCombatLog.txt Pull 1 from byte 0, got %d pulls", len(pulls))
	}
}

func TestParseCombatLogTimestampMsOffsetsDSTAndDotlessFormats(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{"negative hour offset", "11/6/2026 15:49:32.330-7  ENCOUNTER_END,1", "2026-11-06T22:49:32.330Z"},
		{"positive hour+min offset", "11/25/2026 22:56:00.000+05:30  ENCOUNTER_END,1", "2026-11-25T17:26:00.000Z"},
		{"negative hour+min offset", "11/25/2026 22:56:00.000-3:30  ENCOUNTER_END,1", "2026-11-26T02:26:00.000Z"},
		{"wow forever unsigned +13", "12/14/2026 00:05:21.95213  ENCOUNTER_END,1", "2026-12-13T11:05:21.952Z"},
		{"wow forever unsigned +8", "11/25/2026 22:56:00.0008  ENCOUNTER_END,1", "2026-11-25T14:56:00.000Z"},
		{"leading space not unsigned offset", "11/6/2026 15:49:32.330 2  ENCOUNTER_END,1", "2026-11-06T15:49:32.330Z"},
		{"dotless negative offset", "12/19/2026 20:00:30-6  ENCOUNTER_END,1", "2026-12-20T02:00:30.000Z"},
		{"dotless positive offset", "12/19/2026 20:00:30+2  ENCOUNTER_END,1", "2026-12-19T18:00:30.000Z"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ms, ok := parseCombatLogTimestampMs([]byte(tc.line))
			if !ok {
				t.Fatalf("failed to parse %q", tc.line)
			}
			got := time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
			if got != tc.want {
				t.Fatalf("parseCombatLogTimestampMs(%q) = %s, want %s", tc.line, got, tc.want)
			}
		})
	}

	// DST fall-back: 01:59:59.900-5 -> 01:00:00.100-6 is +200ms in real time (not -59m59.8s).
	beforeFall, ok1 := parseCombatLogTimestampMs([]byte("11/1/2026 01:59:59.900-5  ENCOUNTER_END,1"))
	afterFall, ok2 := parseCombatLogTimestampMs([]byte("11/1/2026 01:00:00.100-6  UNIT_DIED,1"))
	if !ok1 || !ok2 || afterFall-beforeFall != 200 {
		t.Fatalf("DST fall-back diff = %d (ok=%v,%v), want 200ms", afterFall-beforeFall, ok1, ok2)
	}

	// DST spring-forward: 01:59:59.900-6 -> 03:00:00.100-5 is +200ms in real time (not +1h0m0.2s).
	beforeSpring, ok1 := parseCombatLogTimestampMs([]byte("3/8/2026 01:59:59.900-6  ENCOUNTER_END,1"))
	afterSpring, ok2 := parseCombatLogTimestampMs([]byte("3/8/2026 03:00:00.100-5  UNIT_DIED,1"))
	if !ok1 || !ok2 || afterSpring-beforeSpring != 200 {
		t.Fatalf("DST spring-forward diff = %d (ok=%v,%v), want 200ms", afterSpring-beforeSpring, ok1, ok2)
	}
}

func TestCombatLogReloadClearsOnSavedVarsWriteEvenWhenDisabledOrSignedOut(t *testing.T) {
	wow := t.TempDir()
	if _, err := installFor(wow, false); err != nil {
		t.Fatal(err)
	}
	svDir := filepath.Join(wow, "WTF", "Account", "TESTACC", "SavedVariables")
	if err := os.MkdirAll(svDir, 0o755); err != nil {
		t.Fatal(err)
	}
	svPath := filepath.Join(svDir, "thott-bot-chat.lua")
	if err := os.WriteFile(svPath, []byte("thott_bot_chat_sync = {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	on := true
	off := false
	acc := &accountStore{token: &accountToken{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	a := &app{
		wowDir:   wow,
		running:  true,
		account:  acc,
		settings: settings{CombatLogSync: &on},
	}
	a.combatLogs = newCombatLogSyncer(acc, nil)
	a.syncer = newSyncer(acc, nil)
	a.syncer.onSavedVarsWritten = a.onSavedVarsWritten

	// Start WoW with combat logs enabled.
	a.reconcileCombatLog(wow, false)
	a.onWowStartedCombatLog(wow)

	// Toggle combat logs OFF while WoW is running -> combatLogReload becomes true.
	a.mu.Lock()
	a.settings.CombatLogSync = &off
	a.mu.Unlock()
	a.reconcileCombatLog(wow, true)
	a.mu.Lock()
	reload := a.combatLogReload
	writtenAt := a.combatLogCfgWrittenAt
	a.mu.Unlock()
	if !reload || writtenAt.IsZero() {
		t.Fatalf("expected combatLogReload=true and combatLogCfgWrittenAt set, got reload=%v writtenAt=%v", reload, writtenAt)
	}

	// A stale SavedVariables write timestamped before config write must NOT clear combatLogReload.
	a.onSavedVarsWritten(writtenAt.Add(-time.Second))
	a.mu.Lock()
	reload = a.combatLogReload
	a.mu.Unlock()
	if !reload {
		t.Fatalf("stale SavedVariables event before config write must not clear combatLogReload")
	}

	// Sign out too, start watchSavedVariables, and simulate WoW flushing SavedVariables on /reload.
	acc.mu.Lock()
	acc.token = nil
	acc.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	cleared := make(chan struct{}, 1)
	orig := a.syncer.onSavedVarsWritten
	a.syncer.onSavedVarsWritten = func(at time.Time) {
		orig(at)
		select {
		case cleared <- struct{}{}:
		default:
		}
	}
	go func() {
		a.syncer.watchSavedVariables(ctx, wow)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Simulate WoW flushing SavedVariables on /reload in town while disabled & signed out.
	deadline := time.After(2 * time.Second)
	for {
		if err := os.WriteFile(svPath, []byte("thott_bot_chat_sync = { reloaded = true }\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		select {
		case <-cleared:
			goto doneWaiting
		case <-time.After(25 * time.Millisecond):
		case <-deadline:
			t.Fatal("timed out waiting for watchSavedVariables onSavedVarsWritten callback")
		}
	}
doneWaiting:

	a.mu.Lock()
	reload = a.combatLogReload
	wowState := a.combatLogWoWState
	a.mu.Unlock()
	if reload || wowState {
		t.Fatalf("expected /reload SavedVariables write to clear combatLogReload and sync combatLogWoWState=false, got reload=%v wowState=%v", reload, wowState)
	}
}

func TestCombatLogMissingAddonFolderAndStaleDirGuard(t *testing.T) {
	emptyWow := t.TempDir()
	if err := writeCombatLogConfig(emptyWow, true); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected fs.ErrNotExist when addon folder missing, got %v", err)
	}

	on := true
	acc := &accountStore{token: &accountToken{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	a := &app{
		wowDir:   emptyWow,
		running:  true,
		account:  acc,
		settings: settings{CombatLogSync: &on},
	}
	a.combatLogs = newCombatLogSyncer(acc, nil)
	a.reconcileCombatLog(emptyWow, true)
	a.mu.Lock()
	known, reload := a.combatLogCfgKnown, a.combatLogReload
	a.mu.Unlock()
	if known || reload {
		t.Fatalf("missing addon dir must not commit cfgKnown or combatLogReload: known=%v reload=%v", known, reload)
	}
	a.stopCombatLogWatcher(false)

	// Stale-dir guard: if a.wowDir changed (e.g. chooseFolder), stale calls for oldDir must be ignored.
	oldWow := t.TempDir()
	if _, err := installFor(oldWow, false); err != nil {
		t.Fatal(err)
	}
	newWow := t.TempDir()
	a.mu.Lock()
	a.wowDir = newWow
	a.mu.Unlock()

	a.reconcileCombatLog(oldWow, true)
	a.onWowStartedCombatLog(oldWow)
	a.syncCombatLogAfterInstall(oldWow)
	a.mu.Lock()
	watchDir := a.combatLogWatchDir
	a.mu.Unlock()
	if watchDir != "" {
		t.Fatalf("stale-dir call started watcher on %q", watchDir)
	}
	oldCfg, err := os.ReadFile(filepath.Join(addOnsDir(oldWow), "thott-bot-chat", "CombatLogConfig.lua"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(oldCfg), "thott_bot_auto_combat_log = true") {
		t.Fatalf("stale-dir call overwrote CombatLogConfig.lua in old wow dir: %q", string(oldCfg))
	}
}

func TestCombatLogLoadPendingCapsNewestToOldestAndNulDrainRecovers(t *testing.T) {
	// Verify loadPending keeps only the newest maxQueue files in FIFO order and deletes excess older files.
	pendingDir := t.TempDir()
	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	c1 := newCombatLogSyncer(nil, nil)
	c1.now = func() time.Time {
		now = now.Add(time.Millisecond)
		return now
	}
	c1.maxQueue = 10
	c1.setPendingDir(pendingDir, false)
	for i := 1; i <= 5; i++ {
		c1.enqueue(combatPull{
			fileName: fmt.Sprintf("pull-%d.txt", i),
			raw:      []byte(sampleCombatPullLines(fmt.Sprintf("Boss %d", i), 16)),
		})
	}

	var uploaded []string
	client := handlerClient(func(w http.ResponseWriter, r *http.Request) {
		uploaded = append(uploaded, r.Header.Get("X-Thott-Log-File"))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true,"saved":[]}`))
	})
	acc := &accountStore{token: &accountToken{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	c2 := newCombatLogSyncer(acc, nil)
	c2.client = client
	c2.maxQueue = 2
	c2.setPendingDir(pendingDir, true)

	entries, _ := os.ReadDir(pendingDir)
	if len(entries) != 2 {
		t.Fatalf("expected loadPending to prune excess older files down to 2, got %d", len(entries))
	}
	c2.uploadNext(context.Background())
	c2.uploadNext(context.Background())
	if strings.Join(uploaded, ",") != "pull-4.txt,pull-5.txt" {
		t.Fatalf("expected newest 2 pulls in FIFO order [pull-4.txt, pull-5.txt], got %v", uploaded)
	}

	// Verify drainCurrentFile forces NUL skip immediately on rotation and clears t.skip after NUL.
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "Logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	curFile := filepath.Join(logsDir, "WoWCombatLog-121926_190000.txt")
	if err := os.WriteFile(curFile, []byte("12/19/2026 19:00:00.000-6  COMBAT_LOG_VERSION,22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tail := &combatLogTail{logsDir: logsDir}
	tail.read(now)

	// Append an overlong line (>64KiB without newline -> sets t.skip=true), followed by NULs and a valid pull,
	// then immediately rotate to a new file so drainCurrentFile must recover past NUL + clear t.skip!
	f, err := os.OpenFile(curFile, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte(strings.Repeat("x", combatLogLineLimit+100)))
	_, _ = f.Write([]byte{0, 0, 0, 0})
	_, _ = f.WriteString(sampleCombatPullLines("Post Nul Drain Boss", 16))
	f.Close()

	rotFile := filepath.Join(logsDir, "WoWCombatLog-121926_200000.txt")
	if err := os.WriteFile(rotFile, []byte("12/19/2026 20:00:00.000-6  COMBAT_LOG_VERSION,22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(rotFile, future, future)

	pulls := tail.read(now.Add(100 * time.Millisecond))
	if len(pulls) != 1 || !strings.Contains(string(pulls[0].raw), "Post Nul Drain Boss") {
		t.Fatalf("expected drainCurrentFile to skip NUL and clear t.skip on rotation, got %d pulls", len(pulls))
	}
}

func TestCombatLogSlicerInactivityTimeoutIgnoresFriendlyChatter(t *testing.T) {
	now := time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	var s combatLogSlicer

	s.feedLine([]byte(`12/19/2026 20:00:01.000-6  ENCOUNTER_START,1084,"Onyxia",9,40,249`), "WoWCombatLog.txt", now)
	for i := 0; i < 16; i++ {
		line := fmt.Sprintf(`12/19/2026 20:00:%02d.000-6  SPELL_DAMAGE,Player-1-1,"Tank",0x514,0x0,Creature-0-1-249-0-10184-1,"Onyxia",0x10a48,0x0,78,"Heroic Strike",0x1,400`, 2+i)
		s.feedLine([]byte(line), "WoWCombatLog.txt", now.Add(time.Duration(i)*time.Second))
	}
	lastHostile := now.Add(15 * time.Second)

	// After an unclosed wipe/reset, friendly-only drinking and rebuffing every 15s must NOT keep the pull open past 120s.
	for sec := 15; sec <= 105; sec += 15 {
		ts := lastHostile.Add(time.Duration(sec) * time.Second)
		line := fmt.Sprintf(`12/19/2026 20:%02d:%02d.000-6  SPELL_AURA_APPLIED,Player-1-2,"Heli",0x514,0x0,Player-1-1,"Tank",0x514,0x0,10938,"Power Word: Fortitude",0x2,BUFF`, (16+sec)/60, (16+sec)%60)
		if got := s.feedLine([]byte(line), "WoWCombatLog.txt", ts); len(got) != 0 {
			t.Fatalf("unexpected early emit at +%ds after last hostile line", sec)
		}
		if _, ok := s.tick("WoWCombatLog.txt", ts); ok {
			t.Fatalf("unexpected early tick emit at +%ds after last hostile line", sec)
		}
	}

	p, ok := s.tick("WoWCombatLog.txt", lastHostile.Add(combatLogInactivityTimeout))
	if !ok || !strings.Contains(string(p.raw), "Onyxia") {
		t.Fatalf("expected pull to emit at 120s after last hostile activity despite friendly chatter")
	}
}
