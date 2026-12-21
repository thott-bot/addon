package main

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseSavedSyncReadsWoWSavedVariables(t *testing.T) {
	lua := `
thott_bot_chat_settings = {
	["scale"] = 1,
}
thott_bot_chat_sync = {
	["us:nightslayer:mankrik"] = {
		["v"] = 1,
		["key"] = "us:nightslayer:mankrik",
		["at"] = 1790000000,
		["region"] = "us",
		["realm"] = "Nightslayer",
		["name"] = "Mankrik",
		["level"] = 60,
		["class"] = "WARRIOR",
		["race"] = "Orc",
		["faction"] = "Horde",
		["money"] = 123456,
		["bind"] = "Orgrimmar",
		["equipped"] = {
			{ ["slot"] = 16, ["id"] = 19019, ["enchant"] = 1900, ["dur"] = 110, ["maxDur"] = 120 },
		},
		["bags"] = {
			{ ["id"] = 13446, ["count"] = 5 },
		},
		["bank"] = {
			{ ["id"] = 18821, ["count"] = 1 },
		},
		["quests"] = {
			{
				["id"] = 4921,
				["title"] = "Lost in Battle",
				["level"] = 20,
				["complete"] = true,
				["objectives"] = {
					{ ["have"] = 1, ["need"] = 1, ["text"] = "Find Mankrik's Wife" },
				},
			},
		},
		["skills"] = {
			{ ["name"] = "Blacksmithing", ["rank"] = 300, ["max"] = 300 },
		},
		["recipes"] = {
			["Blacksmithing"] = { "Lionheart Helm", "Arcanite Reaper" },
		},
		["lockouts"] = {
			{ ["name"] = "Molten Core", ["diff"] = "40 Player", ["raid"] = true, ["resetAt"] = 1790500000, ["progress"] = 8, ["total"] = 10 },
		},
	},
}
`
	snaps, err := parseSavedSync(lua)
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 1 {
		t.Fatalf("got %d snapshots, want 1", len(snaps))
	}
	s := snaps[0]
	if s.Name != "Mankrik" || s.Realm != "Nightslayer" || s.Money != 123456 || s.Bind != "Orgrimmar" {
		t.Fatalf("basic fields: %+v", s)
	}
	if len(s.Equipped) != 1 || s.Equipped[0].ID != 19019 || s.Equipped[0].Enchant != 1900 {
		t.Fatalf("equipped: %+v", s.Equipped)
	}
	if len(s.Bags) != 1 || s.Bags[0].Count != 5 || len(s.Bank) != 1 || s.Bank[0].ID != 18821 {
		t.Fatalf("bags/bank: %+v / %+v", s.Bags, s.Bank)
	}
	if len(s.Quests) != 1 || !s.Quests[0].Complete || len(s.Recipes["Blacksmithing"]) != 2 || len(s.Lockouts) != 1 {
		t.Fatalf("quests/recipes/lockouts: %+v / %+v / %+v", s.Quests, s.Recipes, s.Lockouts)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSyncerDeduplicatesAndUploadsGzippedSnapshot(t *testing.T) {
	acct := &accountStore{
		path:  filepath.Join(t.TempDir(), "account.json"),
		token: &accountToken{AccessToken: "tok_test"},
	}
	var uploads []syncSnapshot
	s := newSyncer(acct, nil)
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer tok_test" || r.Header.Get("Content-Encoding") != "gzip" {
			t.Fatalf("unexpected headers: %v", r.Header)
		}
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		defer gz.Close()
		var got syncSnapshot
		if err := json.NewDecoder(gz).Decode(&got); err != nil {
			t.Fatal(err)
		}
		uploads = append(uploads, got)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})}

	snap := syncSnapshot{V: 1, Key: "us:nightslayer:mankrik", At: 100, Region: "us", Realm: "Nightslayer", Name: "Mankrik", Level: 60, Money: 500}
	s.upload(context.Background(), snap, false)
	// Same state with newer timestamp must not re-upload.
	snap.At = 200
	s.upload(context.Background(), snap, false)
	if len(uploads) != 1 {
		t.Fatalf("expected 1 upload after dedup, got %d", len(uploads))
	}
	// Interactive Sync Now with unchanged state refreshes confirmation timestamp without another POST.
	s.upload(context.Background(), snap, true)
	if len(uploads) != 1 {
		t.Fatalf("expected unchanged interactive sync not to re-POST, got %d", len(uploads))
	}
	// Gold changed -> uploads again.
	snap.Money = 900
	s.upload(context.Background(), snap, false)
	if len(uploads) != 2 || uploads[1].Money != 900 {
		t.Fatalf("expected second upload after change, got %+v", uploads)
	}
}

func TestLogTailExtractsSyncSnapshots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Logs", "General.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("11/23 19:40:02.118  [N] Client started\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var got []byte
	tail := &logTail{path: path, onSync: func(raw []byte) { got = append([]byte(nil), raw...) }}
	tail.read()

	raw := []byte(`{"v":1,"key":"us:nightslayer:mankrik","name":"Mankrik","realm":"Nightslayer","region":"us","level":60,"money":4200}`)
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	zw.Write(raw)
	zw.Close()
	comp := zbuf.Bytes()
	stream := make([]byte, 2+len(comp))
	binary.BigEndian.PutUint16(stream, uint16(len(comp)))
	copy(stream[2:], comp)
	for len(stream)%5 != 0 {
		stream = append(stream, 0)
	}
	line := fmt.Sprintf("11/23 19:41:31.260  [N][Lua] TBCS1_1790000000_1_1_1_%s\r\n", logEncoding.EncodeToString(stream))
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(line)
	f.Close()

	if pkts := tail.read(); len(pkts) != 0 {
		t.Fatalf("sync line decoded as chat packet: %+v", pkts)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("got sync payload %q, want %q", got, raw)
	}
}

func TestInstallForSyncOnlySkipsChannelBloat(t *testing.T) {
	wow := t.TempDir()
	if _, err := installFor(wow, false); err != nil {
		t.Fatal(err)
	}
	if installNeededFor(wow, false) {
		t.Fatal("sync-only install still reports needed")
	}
	entries, err := os.ReadDir(addOnsDir(wow))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "thott-bot-chat" {
		t.Fatalf("expected only 1 clean addon folder, got %d entries", len(entries))
	}
}

func TestLocalUIAuthAndStatus(t *testing.T) {
	acct := &accountStore{path: filepath.Join(t.TempDir(), "account.json"), token: &accountToken{AccessToken: "tok"}}
	syncer := newSyncer(acct, nil)
	a := &app{wowDir: "/wow", account: acct, syncer: syncer}
	ui := newLocalUI(a)
	h := ui.handler()

	// Missing token rejected.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// Cross-origin request rejected.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/status?t="+ui.token, nil)
	req.Header.Set("Origin", "https://evil.example")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign origin, got %d", rec.Code)
	}

	// Valid request returns status JSON.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status?t="+ui.token, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var st uiStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || !st.SignedIn || st.WowDir != "/wow" {
		t.Fatalf("unexpected status: %+v (%v)", st, err)
	}
}

func TestLocalUISingleTabSignInFlow(t *testing.T) {
	acct := &accountStore{
		path:    filepath.Join(t.TempDir(), "account.json"),
		siteURL: thottSiteURL,
		mcpURL:  thottMCPURL,
		client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/register":
					return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(`{"client_id":"cid-1"}`)), Header: http.Header{}}, nil
				case "/token":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"access_token":"acc-1","refresh_token":"ref-1","expires_in":3600}`)), Header: http.Header{}}, nil
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
				}
			}),
		},
	}
	a := &app{ctx: context.Background(), wowDir: "", account: acct}
	ui := newLocalUI(a)
	h := ui.handler()

	// Step 1: GET /signin redirects the same tab to https://thott.bot/authorize.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:45123/signin?t="+ui.token, nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302 from /signin, got %d", rec.Code)
	}
	authLoc := rec.Header().Get("Location")
	if !strings.HasPrefix(authLoc, thottSiteURL+"/authorize?") || !strings.Contains(authLoc, "redirect_uri=http%3A%2F%2F127.0.0.1%3A45123%2Foauth%2Fcallback") {
		t.Fatalf("unexpected authorize redirect: %s", authLoc)
	}
	u, err := url.Parse(authLoc)
	if err != nil {
		t.Fatal(err)
	}
	state := u.Query().Get("state")

	// Step 2: Callback in the same tab exchanges code and redirects straight back to /?t=<token>.
	rec = httptest.NewRecorder()
	cbReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:45123/oauth/callback?code=abc&state="+state, nil)
	h.ServeHTTP(rec, cbReq)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/?t="+ui.token {
		t.Fatalf("expected 302 back to /?t=..., got %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
	if !acct.signedIn() {
		t.Fatal("account should be signed in after single-tab callback")
	}

	// Cancelling an active sign-in (with matching state) returns quietly without ?signin=cancelled or error.
	rec = httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:45123/signin?t="+ui.token, nil)
	h.ServeHTTP(rec, req2)
	u2, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("bad second authorize URL: %v", err)
	}
	rec = httptest.NewRecorder()
	cancelReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:45123/oauth/callback?error=access_denied&state="+u2.Query().Get("state"), nil)
	h.ServeHTTP(rec, cancelReq)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/?t="+ui.token {
		t.Fatalf("expected quiet 302 back to /?t=..., got %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestBattlenetLinkingLifecycleAndErrors(t *testing.T) {
	now := time.Unix(1790000000, 0)
	acct := &accountStore{
		path:  filepath.Join(t.TempDir(), "account.json"),
		token: &accountToken{AccessToken: "tok_test"},
	}
	var statusResp string
	var linkCode int
	var linkResp string

	s := newSyncer(acct, nil)
	s.now = func() time.Time { return now }
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/battlenet-link") {
			return &http.Response{StatusCode: linkCode, Body: io.NopCloser(strings.NewReader(linkResp)), Header: http.Header{}}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(statusResp)), Header: http.Header{}}, nil
	})}
	acct.onSignOut = s.reset

	// Start Battle.net link -> waiting phase.
	linkCode = http.StatusOK
	linkResp = fmt.Sprintf(`{"url":"https://thott.bot/link/abc?start=1","issued":%d,"expires":%d}`, now.UnixMilli(), now.Add(10*time.Minute).UnixMilli())
	u, _, _, prob := s.startBattlenetLink(context.Background())
	if prob != "" || u != "https://thott.bot/link/abc?start=1" {
		t.Fatalf("startBattlenetLink: url=%q prob=%q", u, prob)
	}
	_, bn := s.accountSummary()
	if bn.Phase != "waiting" {
		t.Fatalf("expected waiting, got %+v", bn)
	}

	// Claim pending -> loading, then slow past 30s.
	statusResp = fmt.Sprintf(`{"account":"player@example.com","email":"player@example.com","plan":"unlimited","battlenetAvailable":true,"battlenetLinked":false,"battlenetCharacters":0,"claim":{"pending":true,"since":%d}}`, now.Add(2*time.Second).UnixMilli())
	now = now.Add(3 * time.Second)
	s.checkStatus(context.Background())
	as, bn := s.accountSummary()
	if as.Email != "player@example.com" || as.Plan != "unlimited" || bn.Phase != "loading" || bn.Slow {
		t.Fatalf("expected loading (not slow), got acct=%+v bn=%+v", as, bn)
	}
	now = now.Add(35 * time.Second)
	_, bn = s.accountSummary()
	if bn.Phase != "loading" || !bn.Slow {
		t.Fatalf("expected slow loading past 30s, got %+v", bn)
	}

	// Every terminal failure reason surfaces cleanly.
	for _, reason := range []string{"declined", "no_scope", "failed", "busy", "wrong_account"} {
		linkResp = fmt.Sprintf(`{"url":"https://thott.bot/link/x?start=1","issued":%d,"expires":%d}`, now.UnixMilli(), now.Add(10*time.Minute).UnixMilli())
		s.startBattlenetLink(context.Background())
		statusResp = fmt.Sprintf(`{"battlenetAvailable":true,"battlenetLinked":false,"battlenetCharacters":0,"claim":{"pending":false,"since":%d,"result":%q}}`, now.Add(time.Second).UnixMilli(), reason)
		s.checkStatus(context.Background())
		_, bn = s.accountSummary()
		if bn.Phase != "unlinked" || bn.Problem != reason || bn.ProblemMessage == "" {
			t.Fatalf("reason %s: got %+v", reason, bn)
		}
	}

	// Linked with 0 WoW Forever characters -> no_characters.
	linkResp = fmt.Sprintf(`{"url":"https://thott.bot/link/z?start=1","issued":%d,"expires":%d}`, now.UnixMilli(), now.Add(10*time.Minute).UnixMilli())
	s.startBattlenetLink(context.Background())
	statusResp = fmt.Sprintf(`{"battlenetAvailable":true,"battlenetLinked":true,"battlenetCharacters":0,"claim":{"pending":false,"since":%d,"result":"linked"}}`, now.Add(time.Second).UnixMilli())
	s.checkStatus(context.Background())
	_, bn = s.accountSummary()
	if bn.Phase != "no_characters" || !bn.Linked || bn.ProblemMessage == "" {
		t.Fatalf("expected no_characters, got %+v", bn)
	}

	// Linked with characters -> linked; unlinked later on site -> unlinked.
	statusResp = `{"battlenetAvailable":true,"battlenetLinked":true,"battlenetCharacters":3}`
	s.checkStatus(context.Background())
	_, bn = s.accountSummary()
	if bn.Phase != "linked" || bn.CharacterCount != 3 {
		t.Fatalf("expected linked with 3 chars, got %+v", bn)
	}
	statusResp = `{"battlenetAvailable":true,"battlenetLinked":false,"battlenetCharacters":0}`
	s.checkStatus(context.Background())
	_, bn = s.accountSummary()
	if bn.Phase != "unlinked" || bn.Linked {
		t.Fatalf("expected unlinked after site unlink, got %+v", bn)
	}

	// Link pass expiry past 10 minutes -> expired.
	linkResp = fmt.Sprintf(`{"url":"https://thott.bot/link/exp?start=1","issued":%d,"expires":%d}`, now.UnixMilli(), now.Add(10*time.Minute).UnixMilli())
	s.startBattlenetLink(context.Background())
	now = now.Add(11 * time.Minute)
	_, bn = s.accountSummary()
	if bn.Phase != "unlinked" || bn.Problem != "expired" {
		t.Fatalf("expected expired, got %+v", bn)
	}

	// Sign-out clears cached account/sync state cleanly.
	statusResp = `{"account":"player@example.com","email":"player@example.com","plan":"unlimited","battlenetAvailable":true,"battlenetLinked":true,"battlenetCharacters":2}`
	s.checkStatus(context.Background())
	acct.signOut()
	as, bn = s.accountSummary()
	if as.Email != "" || bn.Linked || bn.CharacterCount != 0 {
		t.Fatalf("signOut did not reset syncer: acct=%+v bn=%+v", as, bn)
	}
}

func TestOfflineCLICheckAndSeparatedErrors(t *testing.T) {
	on := true
	a := &app{
		wowDir:    "/wow",
		settings:  settings{InGameChat: &on},
		findAgent: func(string) string { return "" },
		folderErr: "WoW Forever isn't in that folder. Choose your World of Warcraft or _forever_ folder.",
	}
	a.refreshCLIStatus()
	st := a.uiStatus()
	if st.ChatProblem == "" {
		t.Fatal("expected ChatProblem when In-Game Chat is on and no CLI is installed, even with WoW closed")
	}
	if st.FolderError != "WoW Forever isn't in that folder. Choose your World of Warcraft or _forever_ folder." || st.Error != "" {
		t.Fatalf("expected FolderError separated from generic Error, got folderErr=%q err=%q", st.FolderError, st.Error)
	}
}

func TestParseSavedSyncEmptyRecipesAndDecimalEscapes(t *testing.T) {
	lua := `
thott_bot_chat_sync = {
	["us:forever:hi hat"] = {
		["v"] = 1,
		["key"] = "us:forever:hi hat",
		["at"] = 1790000000,
		["region"] = "us",
		["realm"] = "Forever",
		["name"] = "Hi Hat",
		["zone"] = "Caf\195\169 Stormwind",
		["level"] = 1,
		["money"] = 42,
		["recipes"] = {},
	},
}
`
	snaps, err := parseSavedSync(lua)
	if err != nil {
		t.Fatalf("parseSavedSync error: %v", err)
	}
	if len(snaps) != 1 {
		t.Fatalf("expected 1 snapshot even with empty recipes table, got %d", len(snaps))
	}
	if snaps[0].Zone != "Café Stormwind" {
		t.Fatalf("expected decimal UTF-8 escape decoded, got %q", snaps[0].Zone)
	}
}

func TestParseSavedSyncSkipsIncompleteSnapshots(t *testing.T) {
	lua := `
thott_bot_chat_sync = {
	["us::old"] = {
		["v"] = 1,
		["key"] = "us::old",
		["at"] = 1700000000,
		["region"] = "us",
		["realm"] = "",
		["name"] = "OldChar",
	},
	["us:forever:hi hat"] = {
		["v"] = 1,
		["key"] = "us:forever:hi hat",
		["at"] = 1700000100,
		["region"] = "us",
		["realm"] = "Forever",
		["name"] = "Hi Hat",
	},
}
`
	snaps, err := parseSavedSync(lua)
	if err != nil {
		t.Fatalf("parseSavedSync error: %v", err)
	}
	if len(snaps) != 1 || snaps[0].Name != "Hi Hat" {
		t.Fatalf("expected only complete snapshot 'Hi Hat', got %+v", snaps)
	}
}

func TestDoAuthedRetriesOnceOn401AndThrottledSyncDoesNotCacheHash(t *testing.T) {
	refreshes := 0
	syncCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			refreshes++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"fresh-tok","refresh_token":"fresh-ref","expires_in":3600}`))
			return
		}
		if r.URL.Path == "/sync" && r.Method == http.MethodPost {
			syncCalls++
			if r.Header.Get("Authorization") != "Bearer fresh-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"key":"us:forever:hi hat","throttled":true,"battlenetLinked":true}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	acct := &accountStore{
		path:    filepath.Join(t.TempDir(), "account.json"),
		siteURL: srv.URL,
		mcpURL:  srv.URL,
		client:  srv.Client(),
		token: &accountToken{
			ClientID:     "cid",
			AccessToken:  "stale-tok",
			RefreshToken: "ref-1",
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		},
	}
	s := newSyncer(acct, nil)
	s.endpoint = srv.URL + "/sync"
	s.client = srv.Client()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.upload(ctx, syncSnapshot{V: 1, Key: "us:forever:hi hat", At: 1790000100, Region: "us", Realm: "Forever", Name: "Hi Hat", Level: 1}, false)

	if refreshes != 1 {
		t.Fatalf("expected 1 forced refresh on 401, got %d", refreshes)
	}
	if !acct.signedIn() {
		t.Fatal("expected user to stay signed in after successful 401 refresh+retry")
	}
	if syncCalls != 2 {
		t.Fatalf("expected 2 sync attempts (stale 401 + fresh retry), got %d", syncCalls)
	}
	s.mu.Lock()
	_, cached := s.hashes["us:forever:hi hat"]
	s.mu.Unlock()
	if cached {
		t.Fatal("throttled response must not cache snapshot hash")
	}
}

func TestLocalUIOAuthCallbackDoesNotLeakTokenAndChecksHost(t *testing.T) {
	a := &app{account: &accountStore{}}
	ui := newLocalUI(a)
	ui.base = "http://127.0.0.1:41234"
	h := ui.handler()

	// Bad Host header is rejected with 403.
	reqBadHost := httptest.NewRequest(http.MethodGet, "http://evil.example/oauth/callback?error=x", nil)
	reqBadHost.Host = "evil.example"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, reqBadHost)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on foreign Host, got %d", rec.Code)
	}

	// Bad state on valid Host must not leak the local UI token in a redirect.
	reqBadState := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:41234/oauth/callback?error=access_denied&state=bogus", nil)
	reqBadState.Host = "127.0.0.1:41234"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, reqBadState)
	if rec2.Code != http.StatusBadRequest || strings.Contains(rec2.Header().Get("Location"), ui.token) || strings.Contains(rec2.Body.String(), ui.token) {
		t.Fatalf("callback leaked token or redirected on bogus state: code=%d loc=%q", rec2.Code, rec2.Header().Get("Location"))
	}
}

func TestUploadRawAcceptsEmptyLuaTablesFromWoWSerializeJSON(t *testing.T) {
	acct := &accountStore{
		path:  filepath.Join(t.TempDir(), "account.json"),
		token: &accountToken{AccessToken: "tok_test"},
	}
	var uploadedBody string
	s := newSyncer(acct, nil)
	s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		defer gz.Close()
		b, err := io.ReadAll(gz)
		if err != nil {
			t.Fatal(err)
		}
		uploadedBody = string(b)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})}

	// WoW's C_EncodingUtil.SerializeJSON encodes empty Lua tables {} as JSON "{}".
	raw := []byte(`{"v":1,"key":"us:forever:hi hat","at":1790000100,"region":"us","realm":"Forever","name":"Hi Hat","level":45,"money":12345,"equipped":[{"slot":16,"id":19019,"bonus":{}}],"bags":[{"id":3860,"count":20}],"bank":{},"mail":{"money":0,"items":{}},"auctions":null,"quests":{},"skills":{},"recipes":{},"lockouts":{}}`)
	s.uploadRaw(context.Background(), raw)
	if uploadedBody == "" {
		t.Fatal("uploadRaw dropped snapshot containing empty Lua {} tables")
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(uploadedBody), &decoded); err != nil {
		t.Fatalf("uploaded JSON invalid: %v", err)
	}
	// Opened-empty bank must serialize as JSON array [], while unopened auctions stays null.
	if arr, ok := decoded["bank"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("expected opened-empty bank as [], got %#v", decoded["bank"])
	}
	if decoded["auctions"] != nil {
		t.Fatalf("expected unopened auctions as null, got %#v", decoded["auctions"])
	}
}
