package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/fsnotify/fsnotify"
)

type syncSnapshot struct {
	V          int                    `json:"v"`
	Key        string                 `json:"key"`
	At         int64                  `json:"at"`
	Region     string                 `json:"region"`
	Realm      string                 `json:"realm"`
	Name       string                 `json:"name"`
	Level      int                    `json:"level"`
	XP         int64                  `json:"xp,omitempty"`
	XPMax      int64                  `json:"xpMax,omitempty"`
	Rested     int64                  `json:"rested,omitempty"`
	Zone       string                 `json:"zone,omitempty"`
	Subzone    string                 `json:"subzone,omitempty"`
	Class      string                 `json:"class"`
	Race       string                 `json:"race"`
	Faction    string                 `json:"faction"`
	Hardcore   bool                   `json:"hardcore,omitempty"`
	Money      int64                  `json:"money"`
	Currencies luaSlice[syncCurrency] `json:"currencies,omitempty"`
	Bind       string                 `json:"bind,omitempty"`
	Equipped   luaSlice[syncItem]     `json:"equipped,omitempty"`
	Talents    luaSlice[syncTalent]   `json:"talents,omitempty"`
	Bags       luaSlice[syncItem]     `json:"bags,omitempty"`
	Bank       luaSlice[syncItem]     `json:"bank"`
	BankAt     int64                  `json:"bankAt,omitempty"`
	Mail       *syncMail              `json:"mail,omitempty"`
	MailAt     int64                  `json:"mailAt,omitempty"`
	Auctions   luaSlice[syncAuction]  `json:"auctions"`
	AuctionsAt int64                  `json:"auctionsAt,omitempty"`
	Quests     luaSlice[syncQuest]    `json:"quests,omitempty"`
	Skills     luaSlice[syncSkill]    `json:"skills,omitempty"`
	Recipes    syncRecipes            `json:"recipes,omitempty"`
	Lockouts   luaSlice[syncLockout]  `json:"lockouts,omitempty"`
}

// luaSlice tolerates an empty Lua table {} which C_EncodingUtil.SerializeJSON encodes as JSON {}.
type luaSlice[T any] []T

func (s *luaSlice[T]) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*s = nil
		return nil
	}
	if bytes.Equal(trimmed, []byte("{}")) {
		*s = luaSlice[T]{}
		return nil
	}
	var list []T
	if err := json.Unmarshal(trimmed, &list); err != nil {
		return err
	}
	*s = list
	return nil
}

// syncRecipes tolerates an empty Lua table {} which luaParser encodes as JSON [].
type syncRecipes map[string][]string

func (r *syncRecipes) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("[]")) {
		*r = nil
		return nil
	}
	var m map[string][]string
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return err
	}
	*r = m
	return nil
}

type syncTalent struct {
	SpellID int `json:"spellId"`
	Rank    int `json:"rank"`
}

type syncMail struct {
	Money int64              `json:"money"`
	Items luaSlice[syncItem] `json:"items,omitempty"`
}

type syncAuction struct {
	ID       int   `json:"id"`
	Count    int   `json:"count"`
	Buyout   int64 `json:"buyout,omitempty"`
	Bid      int64 `json:"bid,omitempty"`
	TimeLeft int   `json:"timeLeft,omitempty"`
}

type syncCurrency struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type syncItem struct {
	Slot    int           `json:"slot,omitempty"`
	ID      int           `json:"id"`
	Count   int           `json:"count,omitempty"`
	Enchant int           `json:"enchant,omitempty"`
	Suffix  int           `json:"suffix,omitempty"`
	Bonus   luaSlice[int] `json:"bonus,omitempty"`
	Dur     int           `json:"dur,omitempty"`
	MaxDur  int           `json:"maxDur,omitempty"`
}

type syncQuest struct {
	ID         int                     `json:"id"`
	Title      string                  `json:"title"`
	Level      int                     `json:"level"`
	Complete   bool                    `json:"complete,omitempty"`
	Objectives luaSlice[syncObjective] `json:"objectives,omitempty"`
}

type syncObjective struct {
	Have int    `json:"have"`
	Need int    `json:"need"`
	Text string `json:"text"`
}

type syncSkill struct {
	Name string `json:"name"`
	Rank int    `json:"rank"`
	Max  int    `json:"max"`
}

type syncLockout struct {
	Name     string `json:"name"`
	Diff     string `json:"diff,omitempty"`
	Raid     bool   `json:"raid,omitempty"`
	ResetAt  int64  `json:"resetAt"`
	Progress int    `json:"progress"`
	Total    int    `json:"total"`
}

type syncedCharacterSummary struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Realm     string `json:"realm"`
	Region    string `json:"region"`
	Level     int    `json:"level"`
	Class     string `json:"class"`
	Money     int64  `json:"money"`
	Bags      int    `json:"bags"`
	Bank      int    `json:"bank"`
	Mail      int    `json:"mail"`
	Auctions  int    `json:"auctions"`
	UpdatedAt int64  `json:"updatedAt"`
}

type battlenetClaim struct {
	Pending bool   `json:"pending"`
	Since   int64  `json:"since"`
	Result  string `json:"result,omitempty"`
}

type accountStatus struct {
	Account             string          `json:"account,omitempty"`
	Email               string          `json:"email,omitempty"`
	Plan                string          `json:"plan,omitempty"`
	Deleting            bool            `json:"deleting,omitempty"`
	BattlenetAvailable  bool            `json:"battlenetAvailable"`
	BattlenetLinked     bool            `json:"battlenetLinked"`
	BattlenetCharacters int             `json:"battlenetCharacters"`
	Claim               *battlenetClaim `json:"claim,omitempty"`
}

type battlenetLinkOut struct {
	At      int64
	Expires int64
	Ahead   int64
}

type battlenetUIState struct {
	Available      bool   `json:"available"`
	Linked         bool   `json:"linked"`
	CharacterCount int    `json:"characterCount"`
	Phase          string `json:"phase"`
	Slow           bool   `json:"slow,omitempty"`
	Problem        string `json:"problem,omitempty"`
	ProblemMessage string `json:"problemMessage,omitempty"`
}

const (
	battlenetPatience = 30 * time.Second
	offlineMessage    = "Can't reach thott.bot right now. Retrying automatically."
)

var battlenetProblemMessages = map[string]string{
	"declined":      "Battle.net wasn't linked.",
	"no_scope":      "Battle.net didn't share your characters. Try again.",
	"failed":        "Linking Battle.net didn't work. Try again in a minute.",
	"busy":          "thott.bot couldn't link Battle.net. If your account is being deleted, finish that first.",
	"wrong_account": "This browser is signed in to a different thott.bot account. Sign out on thott.bot, then try again.",
	"expired":       "That Battle.net sign-in timed out. Try again.",
	"no_characters": "Battle.net linked, but no WoW Forever characters found.",
}

type syncer struct {
	account            *accountStore
	endpoint           string
	client             *http.Client
	now                func() time.Time
	onChange           func()
	onMarket           func(market string, authoritative bool)
	onSavedVarsWritten func(at time.Time)

	mu           sync.Mutex
	uploadMu     sync.Mutex
	hashes       map[string]string
	latestAt     map[string]int64
	charMarket   map[string]string
	charAuthMkt  map[string]bool
	newestCharAt int64
	newestKey    string
	retryPending bool
	retryAttempt int
	nextRetryAt  time.Time
	chars        map[string]syncedCharacterSummary
	synced       int
	lastAt       time.Time
	lastChar     string
	lastErr      string
	offline      bool
	lastCheck    time.Time
	statusLoaded bool
	acct         accountStatus
	linkOut      *battlenetLinkOut
	linkProblem  string
	loadingSince time.Time
	epoch        uint64
}

func newSyncer(account *accountStore, onChange func()) *syncer {
	return &syncer{
		account:     account,
		endpoint:    thottMCPURL + "/sync",
		client:      &http.Client{Timeout: 15 * time.Second},
		now:         time.Now,
		onChange:    onChange,
		hashes:      map[string]string{},
		latestAt:    map[string]int64{},
		charMarket:  map[string]string{},
		charAuthMkt: map[string]bool{},
		chars:       map[string]syncedCharacterSummary{},
		acct:        accountStatus{BattlenetAvailable: true},
	}
}

func (s *syncer) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *syncer) reset() {
	s.mu.Lock()
	s.hashes = map[string]string{}
	s.latestAt = map[string]int64{}
	s.charMarket = map[string]string{}
	s.charAuthMkt = map[string]bool{}
	s.newestCharAt = 0
	s.newestKey = ""
	s.retryPending = false
	s.retryAttempt = 0
	s.nextRetryAt = time.Time{}
	s.chars = map[string]syncedCharacterSummary{}
	s.synced = 0
	s.lastAt = time.Time{}
	s.lastChar = ""
	s.lastErr = ""
	s.offline = false
	s.lastCheck = time.Time{}
	s.statusLoaded = false
	s.acct = accountStatus{BattlenetAvailable: true}
	s.linkOut = nil
	s.linkProblem = ""
	s.loadingSince = time.Time{}
	s.epoch++
	s.mu.Unlock()
}

func (s *syncer) status() (int, time.Time, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.synced, s.lastAt, s.lastErr
}

func (s *syncer) syncDetails() (lastName string, lastAt int64, lastErr string, offline bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.lastAt.IsZero() {
		lastAt = s.lastAt.Unix()
	}
	return s.lastChar, lastAt, s.lastErr, s.offline
}

func (s *syncer) accountSummary() (accountStatus, battlenetUIState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	nowMs := now.UnixMilli()
	if s.linkOut != nil && (s.acct.Claim == nil || !s.acct.Claim.Pending) && nowMs > s.linkOut.Expires-s.linkOut.Ahead {
		s.linkOut = nil
		s.linkProblem = "expired"
	}
	return s.acct, s.battlenetStateLocked(now)
}

func (s *syncer) battlenetStateLocked(now time.Time) battlenetUIState {
	st := battlenetUIState{
		Available:      !s.statusLoaded || s.acct.BattlenetAvailable,
		Linked:         s.acct.BattlenetLinked,
		CharacterCount: s.acct.BattlenetCharacters,
	}
	if !s.statusLoaded && s.linkOut == nil && s.linkProblem == "" {
		st.Phase = "checking"
		return st
	}
	if s.statusLoaded && !s.acct.BattlenetAvailable {
		st.Phase = "unavailable"
		return st
	}
	if s.acct.Claim != nil && s.acct.Claim.Pending {
		st.Phase = "loading"
		if (!s.loadingSince.IsZero() && now.Sub(s.loadingSince) > battlenetPatience) ||
			(s.acct.Claim.Since > 0 && now.UnixMilli()-s.acct.Claim.Since > battlenetPatience.Milliseconds()) {
			st.Slow = true
		}
		return st
	}
	if s.linkOut != nil {
		st.Phase = "waiting"
		return st
	}
	if s.acct.BattlenetLinked && s.acct.BattlenetCharacters > 0 {
		st.Phase = "linked"
		return st
	}
	if s.acct.BattlenetLinked && s.acct.BattlenetCharacters == 0 {
		st.Phase = "no_characters"
		st.ProblemMessage = battlenetProblemMessages["no_characters"]
		return st
	}
	st.Phase = "unlinked"
	problem := s.linkProblem
	if problem == "" && s.acct.Deleting {
		problem = "busy"
	}
	if problem != "" {
		st.Problem = problem
		st.ProblemMessage = firstOf(battlenetProblemMessages[problem], battlenetProblemMessages["failed"])
	}
	return st
}

func (s *syncer) checkStatus(ctx context.Context) {
	if s.account == nil || !s.account.signedIn() {
		return
	}
	s.mu.Lock()
	epoch := s.epoch
	s.mu.Unlock()
	resp, err := s.account.doAuthed(ctx, s.client, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return req, nil
	})
	if err != nil {
		if (ctx != nil && ctx.Err() != nil) || !s.account.signedIn() {
			return
		}
		s.mu.Lock()
		if s.epoch != epoch {
			s.mu.Unlock()
			return
		}
		changed := !s.offline || s.lastErr != offlineMessage
		s.offline = true
		s.lastErr = offlineMessage
		s.retryPending = true
		s.nextRetryAt = s.clock().Add(fullJitterBackoff(s.retryAttempt, 15*time.Second, 30*time.Minute, 0))
		s.retryAttempt++
		s.mu.Unlock()
		if changed && s.onChange != nil {
			s.onChange()
		}
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8<<10))
		s.mu.Lock()
		if s.epoch != epoch {
			s.mu.Unlock()
			return
		}
		changed := false
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			if !s.offline || s.lastErr != offlineMessage {
				s.offline = true
				s.lastErr = offlineMessage
				changed = true
			}
		} else if !s.statusLoaded {
			// Non-transient status (e.g. 404 before feature launch): exit the initial "checking" phase cleanly.
			s.statusLoaded = true
			changed = true
		}
		s.mu.Unlock()
		if changed && s.onChange != nil {
			s.onChange()
		}
		return
	}
	var st accountStatus
	if json.NewDecoder(io.LimitReader(resp.Body, 8<<10)).Decode(&st) != nil {
		return
	}
	now := s.clock()
	nowMs := now.UnixMilli()
	s.mu.Lock()
	if s.epoch != epoch {
		s.mu.Unlock()
		return
	}
	prevUI := s.battlenetStateLocked(now)
	prevAcct := s.acct
	wasOffline := s.offline
	s.offline = false
	if s.lastErr == offlineMessage {
		s.lastErr = ""
	}
	s.statusLoaded = true
	s.acct = st
	if st.Claim != nil && st.Claim.Pending {
		if s.loadingSince.IsZero() {
			s.loadingSince = now
		}
		s.linkProblem = ""
	} else {
		s.loadingSince = time.Time{}
		if s.linkOut != nil {
			linkSecMs := (s.linkOut.At / 1000) * 1000
			if st.Claim != nil && !st.Claim.Pending && st.Claim.Since >= linkSecMs {
				switch st.Claim.Result {
				case "linked", "moved":
					s.linkOut = nil
					s.linkProblem = ""
				default:
					s.linkOut = nil
					s.linkProblem = firstOf(st.Claim.Result, "failed")
				}
			} else if st.BattlenetLinked && st.BattlenetCharacters > 0 {
				s.linkOut = nil
				s.linkProblem = ""
			} else if nowMs > s.linkOut.Expires-s.linkOut.Ahead {
				s.linkOut = nil
				s.linkProblem = "expired"
			}
		}
	}
	nextUI := s.battlenetStateLocked(now)
	changed := wasOffline || prevUI != nextUI ||
		prevAcct.Account != st.Account || prevAcct.Email != st.Email || prevAcct.Plan != st.Plan ||
		prevAcct.Deleting != st.Deleting || prevAcct.BattlenetLinked != st.BattlenetLinked ||
		prevAcct.BattlenetCharacters != st.BattlenetCharacters || prevAcct.BattlenetAvailable != st.BattlenetAvailable
	s.mu.Unlock()
	if changed && s.onChange != nil {
		s.onChange()
	}
}

func (s *syncer) checkStatusIfStale(ctx context.Context, force bool) {
	now := s.clock()
	s.mu.Lock()
	interval := 30 * time.Second
	if force {
		interval = 250 * time.Millisecond
	} else if s.acct.Claim != nil && s.acct.Claim.Pending {
		if !s.loadingSince.IsZero() && now.Sub(s.loadingSince) > battlenetPatience {
			interval = 5 * time.Second
		} else {
			interval = 750 * time.Millisecond
		}
	} else if s.linkOut != nil {
		interval = 3 * time.Second
	} else if !s.statusLoaded {
		interval = 3 * time.Second
	}
	if !s.lastCheck.IsZero() && now.Sub(s.lastCheck) < interval {
		s.mu.Unlock()
		return
	}
	s.lastCheck = now
	s.mu.Unlock()
	s.checkStatus(ctx)
}

func (s *syncer) startBattlenetLink(ctx context.Context) (linkURL string, issued, expires int64, problem string) {
	if s.account == nil || !s.account.signedIn() {
		return "", 0, 0, "signed_out"
	}
	resp, err := s.account.doAuthed(ctx, s.client, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint+"/battlenet-link", nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return req, nil
	})
	if err != nil {
		if !s.account.signedIn() {
			return "", 0, 0, "signed_out"
		}
		s.mu.Lock()
		s.offline = true
		s.lastErr = offlineMessage
		s.linkProblem = "failed"
		s.mu.Unlock()
		if s.onChange != nil {
			s.onChange()
		}
		return "", 0, 0, "failed"
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return "", 0, 0, "signed_out"
	}
	if resp.StatusCode == http.StatusForbidden {
		s.mu.Lock()
		s.statusLoaded = true
		s.acct.BattlenetAvailable = false
		s.mu.Unlock()
		if s.onChange != nil {
			s.onChange()
		}
		return "", 0, 0, "unavailable"
	}
	if resp.StatusCode == http.StatusConflict {
		s.mu.Lock()
		s.acct.Deleting = true
		s.linkProblem = "busy"
		s.mu.Unlock()
		if s.onChange != nil {
			s.onChange()
		}
		return "", 0, 0, "busy"
	}
	if resp.StatusCode != http.StatusOK {
		s.mu.Lock()
		s.linkProblem = "failed"
		s.mu.Unlock()
		if s.onChange != nil {
			s.onChange()
		}
		return "", 0, 0, "failed"
	}
	var out struct {
		URL     string `json:"url"`
		Issued  int64  `json:"issued"`
		Expires int64  `json:"expires"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&out) != nil || out.URL == "" {
		s.mu.Lock()
		s.linkProblem = "failed"
		s.mu.Unlock()
		if s.onChange != nil {
			s.onChange()
		}
		return "", 0, 0, "failed"
	}
	nowMs := s.clock().UnixMilli()
	if out.Issued == 0 {
		out.Issued = nowMs
	}
	if out.Expires == 0 {
		out.Expires = out.Issued + int64(10*time.Minute/time.Millisecond)
	}
	s.mu.Lock()
	s.offline = false
	if s.lastErr == offlineMessage {
		s.lastErr = ""
	}
	s.linkOut = &battlenetLinkOut{At: out.Issued, Expires: out.Expires, Ahead: out.Issued - nowMs}
	s.linkProblem = ""
	s.mu.Unlock()
	if s.onChange != nil {
		s.onChange()
	}
	return out.URL, out.Issued, out.Expires, ""
}

func (s *syncer) characters() []syncedCharacterSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]syncedCharacterSummary, 0, len(s.chars))
	for _, c := range s.chars {
		out = append(out, c)
	}
	return out
}

func (s *syncer) applyCharMarket(key string, at int64, market string, authoritative bool) {
	if market == "" || s.onMarket == nil {
		return
	}
	s.mu.Lock()
	if authoritative || !s.charAuthMkt[key] {
		s.charMarket[key] = market
		if authoritative {
			s.charAuthMkt[key] = true
		}
	}
	shouldApply := key == s.newestKey || at >= s.newestCharAt
	if at >= s.newestCharAt {
		s.newestCharAt = at
		s.newestKey = key
	}
	chosen := s.charMarket[key]
	chosenAuth := s.charAuthMkt[key]
	s.mu.Unlock()
	if shouldApply && chosen != "" {
		// Always pass authoritative=true when switching to the newest character's resolved market so
		// switching from an older alt's market back to the active main always takes effect.
		s.onMarket(chosen, chosenAuth || key == s.newestKey)
	}
}

func validSnapshot(snap syncSnapshot) bool {
	return snap.V == 1 && snap.Key != "" && snap.Name != "" && snap.Realm != "" && snap.Region != ""
}

func (s *syncer) uploadRaw(ctx context.Context, raw []byte) {
	var snap syncSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		logf("Dropped live sync snapshot: %v", err)
		return
	}
	if !validSnapshot(snap) {
		return
	}
	if m := inferMarketFromSnapshot(snap); m != "" {
		s.applyCharMarket(snap.Key, snap.At, m, false)
	}
	s.upload(ctx, snap, true)
}

func (s *syncer) scanSavedVariables(ctx context.Context, wowDir string) {
	if wowDir == "" {
		return
	}
	pattern := filepath.Join(wowDir, "WTF", "Account", "*", "SavedVariables", "thott-bot-chat.lua")
	files, _ := filepath.Glob(pattern)
	var all []syncSnapshot
	for _, path := range files {
		f, err := openShared(path)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, 8<<20))
		f.Close()
		if err != nil {
			continue
		}
		snaps, err := parseSavedSync(string(data))
		if err != nil {
			continue
		}
		all = append(all, snaps...)
	}
	// Process oldest-to-newest across all account files so the most recently played character wins market selection.
	sort.Slice(all, func(i, j int) bool {
		if all[i].At != all[j].At {
			return all[i].At < all[j].At
		}
		return all[i].Key < all[j].Key
	})
	for _, snap := range all {
		if m := inferMarketFromSnapshot(snap); m != "" {
			s.applyCharMarket(snap.Key, snap.At, m, false)
		}
		if s.account.signedIn() {
			s.upload(ctx, snap, false)
		}
	}
}

func (s *syncer) watchSavedVariables(ctx context.Context, wowDir string) {
	s.scanSavedVariables(ctx, wowDir)
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return
	}
	defer w.Close()

	addDirs := func() {
		dirs, _ := filepath.Glob(filepath.Join(wowDir, "WTF", "Account", "*", "SavedVariables"))
		for _, d := range dirs {
			_ = w.Add(d)
		}
		_ = w.Add(filepath.Join(wowDir, "WTF", "Account"))
	}
	addDirs()
	rescan := time.NewTicker(30 * time.Second)
	defer rescan.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-rescan.C:
			addDirs()
			now := s.clock()
			s.mu.Lock()
			due := s.retryPending && !now.Before(s.nextRetryAt)
			s.mu.Unlock()
			if due && s.account.signedIn() {
				s.scanSavedVariables(ctx, wowDir)
			}
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			if filepath.Base(ev.Name) == "thott-bot-chat.lua" && (ev.Has(fsnotify.Write) || ev.Has(fsnotify.Create) || ev.Has(fsnotify.Rename)) {
				at := time.Now()
				if s.onSavedVarsWritten != nil {
					s.onSavedVarsWritten(at)
				}
				// Let WoW finish flushing the SavedVariables file before reading.
				time.Sleep(150 * time.Millisecond)
				s.scanSavedVariables(ctx, wowDir)
			}
		case _, ok := <-w.Errors:
			if !ok {
				return
			}
		}
	}
}

func (s *syncer) upload(ctx context.Context, snap syncSnapshot, interactive bool) {
	if !s.account.signedIn() {
		return
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	hash := snapshotHash(snap)
	s.mu.Lock()
	epoch := s.epoch
	if s.hashes[snap.Key] == hash || (snap.At > 0 && snap.At < s.latestAt[snap.Key]) {
		knownMarket := s.charMarket[snap.Key]
		knownAuth := s.charAuthMkt[snap.Key]
		unchangedLive := interactive && s.hashes[snap.Key] == hash
		if unchangedLive {
			// Character is already up to date on the server: refresh the confirmation timestamp
			// so an explicit "Sync Now" click shows "Synced just now" without a redundant POST.
			s.lastAt = s.clock()
			s.lastChar = snap.Name
			s.lastErr = ""
		}
		s.mu.Unlock()
		if knownMarket != "" {
			s.applyCharMarket(snap.Key, snap.At, knownMarket, knownAuth)
		}
		if unchangedLive && s.onChange != nil {
			s.onChange()
		}
		return
	}
	s.mu.Unlock()

	body, err := gzipJSON(snap)
	if err != nil {
		return
	}
	resp, err := s.account.doAuthed(ctx, s.client, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Content-Encoding", "gzip")
		return req, nil
	})
	if err != nil {
		if (ctx != nil && ctx.Err() != nil) || !s.account.signedIn() {
			return
		}
		s.mu.Lock()
		if s.epoch != epoch {
			s.mu.Unlock()
			return
		}
		changed := !s.offline || s.lastErr != offlineMessage
		s.offline = true
		s.lastErr = offlineMessage
		s.retryPending = true
		s.nextRetryAt = s.clock().Add(fullJitterBackoff(s.retryAttempt, 15*time.Second, 30*time.Minute, 0))
		s.retryAttempt++
		s.mu.Unlock()
		if changed && s.onChange != nil {
			s.onChange()
		}
		return
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	if resp.StatusCode == http.StatusUnauthorized {
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		logf("Sync failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			ra := parseRetryAfter(resp.Header.Get("Retry-After"))
			s.mu.Lock()
			if s.epoch == epoch {
				s.retryPending = true
				s.nextRetryAt = s.clock().Add(fullJitterBackoff(s.retryAttempt, 15*time.Second, 30*time.Minute, ra))
				s.retryAttempt++
			}
			s.mu.Unlock()
			s.setErr("Couldn't sync right now. Retrying automatically.")
			return
		}
		s.setErr("Couldn't sync characters. Check for an app update.")
		return
	}
	recheckStatus := false
	throttled := false
	if len(respBody) > 0 {
		var ack struct {
			Market          string `json:"market"`
			Throttled       bool   `json:"throttled"`
			BattlenetLinked *bool  `json:"battlenetLinked"`
		}
		if json.Unmarshal(respBody, &ack) == nil {
			throttled = ack.Throttled
			if ack.Market != "" {
				s.applyCharMarket(snap.Key, snap.At, ack.Market, true)
			}
			if ack.BattlenetLinked != nil {
				s.mu.Lock()
				if s.epoch == epoch && s.acct.BattlenetLinked != *ack.BattlenetLinked {
					s.acct.BattlenetLinked = *ack.BattlenetLinked
					recheckStatus = true
				}
				s.mu.Unlock()
			}
		}
	}
	if throttled {
		// Server skipped storing within its 5s cooldown; don't mark hash synced—retry once after cooldown.
		go func(retrySnap syncSnapshot, retryEpoch uint64) {
			t := time.NewTimer(6 * time.Second)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			s.mu.Lock()
			same := s.epoch == retryEpoch
			s.mu.Unlock()
			if same {
				s.upload(ctx, retrySnap, interactive)
			}
		}(snap, epoch)
		return
	}
	now := s.clock()
	s.mu.Lock()
	if s.epoch != epoch {
		s.mu.Unlock()
		return
	}
	s.hashes[snap.Key] = hash
	if snap.At > s.latestAt[snap.Key] {
		s.latestAt[snap.Key] = snap.At
	}
	mailCount := 0
	if snap.Mail != nil {
		mailCount = len(snap.Mail.Items)
	}
	s.chars[snap.Key] = syncedCharacterSummary{
		Key: snap.Key, Name: snap.Name, Realm: snap.Realm, Region: snap.Region,
		Level: snap.Level, Class: snap.Class, Money: snap.Money,
		Bags: len(snap.Bags), Bank: len(snap.Bank), Mail: mailCount,
		Auctions: len(snap.Auctions), UpdatedAt: now.Unix(),
	}
	s.synced = len(s.hashes)
	s.lastAt = now
	s.lastChar = snap.Name
	s.offline = false
	s.lastErr = ""
	s.retryPending = false
	s.retryAttempt = 0
	s.nextRetryAt = time.Time{}
	s.mu.Unlock()
	logf("Synced character %s (%s)", snap.Name, snap.Realm)
	if recheckStatus {
		go s.checkStatus(ctx)
	}
	if s.onChange != nil {
		s.onChange()
	}
}

func (s *syncer) setErr(msg string) {
	s.mu.Lock()
	changed := s.lastErr != msg
	s.lastErr = msg
	s.mu.Unlock()
	if changed && s.onChange != nil {
		s.onChange()
	}
}

func snapshotHash(snap syncSnapshot) string {
	snap.At = 0
	raw, _ := json.Marshal(snap)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func gzipJSON(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// parseSavedSync extracts thott_bot_chat_sync entries from a WoW SavedVariables Lua file.
func parseSavedSync(src string) ([]syncSnapshot, error) {
	idx := strings.Index(src, "thott_bot_chat_sync")
	if idx < 0 {
		return nil, nil
	}
	eq := strings.IndexByte(src[idx:], '=')
	if eq < 0 {
		return nil, nil
	}
	p := &luaParser{s: src[idx+eq+1:]}
	val, err := p.value()
	if err != nil {
		return nil, err
	}
	m, ok := val.(map[string]any)
	if !ok {
		return nil, nil
	}
	var out []syncSnapshot
	for _, rawEntry := range m {
		b, err := json.Marshal(rawEntry)
		if err != nil {
			continue
		}
		var snap syncSnapshot
		if json.Unmarshal(b, &snap) == nil && validSnapshot(snap) {
			out = append(out, snap)
		}
	}
	return out, nil
}

type luaParser struct {
	s string
	i int
}

func (p *luaParser) skipWS() {
	for p.i < len(p.s) {
		if unicode.IsSpace(rune(p.s[p.i])) {
			p.i++
			continue
		}
		if p.i+1 < len(p.s) && p.s[p.i] == '-' && p.s[p.i+1] == '-' {
			for p.i < len(p.s) && p.s[p.i] != '\n' {
				p.i++
			}
			continue
		}
		break
	}
}

func (p *luaParser) value() (any, error) {
	p.skipWS()
	if p.i >= len(p.s) {
		return nil, errors.New("unexpected end")
	}
	switch p.s[p.i] {
	case '{':
		return p.table()
	case '"':
		return p.str()
	default:
		if strings.HasPrefix(p.s[p.i:], "true") {
			p.i += 4
			return true, nil
		}
		if strings.HasPrefix(p.s[p.i:], "false") {
			p.i += 5
			return false, nil
		}
		if strings.HasPrefix(p.s[p.i:], "nil") {
			p.i += 3
			return nil, nil
		}
		return p.number()
	}
}

func (p *luaParser) str() (string, error) {
	p.i++ // opening quote
	var b strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		p.i++
		if c == '"' {
			return b.String(), nil
		}
		if c == '\\' && p.i < len(p.s) {
			esc := p.s[p.i]
			p.i++
			switch esc {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '\\', '"':
				b.WriteByte(esc)
			default:
				if esc >= '0' && esc <= '9' {
					val := int(esc - '0')
					for digits := 1; digits < 3 && p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9'; digits++ {
						val = val*10 + int(p.s[p.i]-'0')
						p.i++
					}
					b.WriteByte(byte(val & 0xff))
				} else {
					b.WriteByte(esc)
				}
			}
			continue
		}
		b.WriteByte(c)
	}
	return "", errors.New("unterminated string")
}

func (p *luaParser) number() (any, error) {
	start := p.i
	if p.i < len(p.s) && (p.s[p.i] == '-' || p.s[p.i] == '+') {
		p.i++
	}
	for p.i < len(p.s) && (p.s[p.i] >= '0' && p.s[p.i] <= '9' || p.s[p.i] == '.' || p.s[p.i] == 'e' || p.s[p.i] == 'E' || p.s[p.i] == '-' || p.s[p.i] == '+') {
		if (p.s[p.i] == '-' || p.s[p.i] == '+') && p.i > start && p.s[p.i-1] != 'e' && p.s[p.i-1] != 'E' {
			break
		}
		p.i++
	}
	raw := p.s[start:p.i]
	if !strings.ContainsAny(raw, ".eE") {
		if iv, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return iv, nil
		}
	}
	return strconv.ParseFloat(raw, 64)
}

func (p *luaParser) table() (any, error) {
	p.i++ // '{'
	obj := map[string]any{}
	arr := []any{}
	isObj := false
	for {
		p.skipWS()
		if p.i >= len(p.s) {
			return nil, errors.New("unterminated table")
		}
		if p.s[p.i] == '}' {
			p.i++
			if isObj {
				return obj, nil
			}
			return arr, nil
		}
		if p.s[p.i] == '[' {
			p.i++
			k, err := p.value()
			if err != nil {
				return nil, err
			}
			p.skipWS()
			if p.i >= len(p.s) || p.s[p.i] != ']' {
				return nil, errors.New("expected ]")
			}
			p.i++
			p.skipWS()
			if p.i >= len(p.s) || p.s[p.i] != '=' {
				return nil, errors.New("expected =")
			}
			p.i++
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			if ks, ok := k.(string); ok {
				isObj = true
				obj[ks] = v
			} else {
				arr = append(arr, v)
			}
		} else {
			save := p.i
			key := p.ident()
			p.skipWS()
			if key != "" && p.i < len(p.s) && p.s[p.i] == '=' {
				p.i++
				v, err := p.value()
				if err != nil {
					return nil, err
				}
				isObj = true
				obj[key] = v
			} else {
				p.i = save
				v, err := p.value()
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
		}
		p.skipWS()
		if p.i < len(p.s) && (p.s[p.i] == ',' || p.s[p.i] == ';') {
			p.i++
		}
	}
}

func (p *luaParser) ident() string {
	start := p.i
	for p.i < len(p.s) && (p.s[p.i] == '_' || p.s[p.i] >= 'a' && p.s[p.i] <= 'z' || p.s[p.i] >= 'A' && p.s[p.i] <= 'Z' || (p.i > start && p.s[p.i] >= '0' && p.s[p.i] <= '9')) {
		p.i++
	}
	return p.s[start:p.i]
}
