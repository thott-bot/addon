package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

//go:embed assets/ui/index.html
var embeddedUIHTML []byte

// localUI serves the desktop app's browser setup and status page strictly on 127.0.0.1,
// guarded by a per-launch random token so other tabs or sites cannot call its endpoints.
// Sign-in runs linearly in the same tab: /signin -> https://thott.bot/authorize -> /oauth/callback -> /.
type localUI struct {
	app   *app
	token string

	mu   sync.Mutex
	base string
	srv  *http.Server
}

type uiStatus struct {
	WowDir          string                   `json:"wowDir"`
	FolderError     string                   `json:"folderError,omitempty"`
	SignedIn        bool                     `json:"signedIn"`
	AuthError       string                   `json:"authError,omitempty"`
	Account         string                   `json:"account,omitempty"`
	Email           string                   `json:"email,omitempty"`
	Plan            string                   `json:"plan,omitempty"`
	AccountDeleting bool                     `json:"accountDeleting,omitempty"`
	BattlenetLinked bool                     `json:"battlenetLinked"`
	Battlenet       battlenetUIState         `json:"battlenet"`
	Running         bool                     `json:"running"`
	AddonConnected  bool                     `json:"addonConnected"`
	Restart         bool                     `json:"restart"`
	Offline         bool                     `json:"offline,omitempty"`
	SetupError      string                   `json:"setupError,omitempty"`
	SyncError       string                   `json:"syncError,omitempty"`
	Error           string                   `json:"error,omitempty"`
	RunWithWoW          bool                     `json:"runWithWoW"`
	RunWithWoWAvailable bool                     `json:"runWithWoWAvailable"`
	InGameChat      bool                     `json:"inGameChat"`
	CombatLogSync      bool                     `json:"combatLogSync"`
	CombatLogReload    bool                     `json:"combatLogReload,omitempty"`
	LastCombatLog      *syncedCombatLogSummary  `json:"lastCombatLog,omitempty"`
	CombatLogError     string                   `json:"combatLogError,omitempty"`
	CombatLogDirBytes  int64                    `json:"combatLogDirBytes,omitempty"`
	CombatLogFileCount int                      `json:"combatLogFileCount,omitempty"`
	ChatStatus      string                   `json:"chatStatus,omitempty"`
	ChatThreads     int                      `json:"chatThreads,omitempty"`
	ChatProblem     string                   `json:"chatProblem,omitempty"`
	LastSyncedName  string                   `json:"lastSyncedName,omitempty"`
	LastSyncedAt    int64                    `json:"lastSyncedAt,omitempty"`
	PricesMarket    string                   `json:"pricesMarket,omitempty"`
	PricesAsOf      string                   `json:"pricesAsOf,omitempty"`
	PricesError     string                   `json:"pricesError,omitempty"`
	Characters      []syncedCharacterSummary `json:"characters"`
}

func newLocalUI(a *app) *localUI {
	return &localUI{app: a, token: randomBase64URL(18)}
}

func (u *localUI) homePath(extra string) string {
	q := url.Values{"t": {u.token}}
	if extra != "" {
		q.Set("signin", extra)
	}
	return "/?" + q.Encode()
}

func (u *localUI) callbackURL(r *http.Request) string {
	u.mu.Lock()
	base := u.base
	u.mu.Unlock()
	if base != "" {
		return base + "/oauth/callback"
	}
	return "http://" + r.Host + "/oauth/callback"
}

func (u *localUI) handler() http.Handler {
	mux := http.NewServeMux()
	auth := func(r *http.Request) bool {
		if r.Header.Get("X-Thott-Token") == u.token {
			return true
		}
		return r.URL.Query().Get("t") == u.token
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" || !auth(r) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(embeddedUIHTML)
	})
	mux.HandleFunc("/signin", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !auth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if u.app.account == nil {
			http.Redirect(w, r, u.homePath("failed"), http.StatusFound)
			return
		}
		authURL, err := u.app.account.beginSignIn(r.Context(), u.callbackURL(r))
		if err != nil {
			logf("Couldn't start sign-in: %v", err)
			http.Redirect(w, r, u.homePath("failed"), http.StatusFound)
			return
		}
		http.Redirect(w, r, authURL, http.StatusFound)
	})
	mux.HandleFunc("/link-battlenet", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !auth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if u.app.syncer == nil {
			http.Redirect(w, r, u.homePath(""), http.StatusFound)
			return
		}
		target, _, _, problem := u.app.syncer.startBattlenetLink(r.Context())
		if problem != "" || target == "" {
			http.Redirect(w, r, u.homePath(""), http.StatusFound)
			return
		}
		http.Redirect(w, r, target, http.StatusFound)
	})
	mux.HandleFunc("/api/battlenet-link", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !auth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if u.app.syncer == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "failed", "status": u.app.uiStatus()})
			return
		}
		target, issued, expires, problem := u.app.syncer.startBattlenetLink(r.Context())
		if problem != "" {
			code := http.StatusBadGateway
			switch problem {
			case "signed_out":
				code = http.StatusUnauthorized
			case "unavailable":
				code = http.StatusForbidden
			case "busy":
				code = http.StatusConflict
			}
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": problem, "status": u.app.uiStatus()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"url": target, "issued": issued, "expires": expires, "status": u.app.uiStatus()})
	})
	mux.HandleFunc("/oauth/callback", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		plainError := func() {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("Sign-in didn't finish. Reopen thott.bot from the system tray and try again.\n"))
		}
		q := r.URL.Query()
		state := q.Get("state")
		if e := q.Get("error"); e != "" {
			if u.app.account == nil || !u.app.account.consumePendingState(state) {
				plainError()
				return
			}
			if e == "access_denied" {
				http.Redirect(w, r, u.homePath(""), http.StatusFound)
				return
			}
			http.Redirect(w, r, u.homePath("failed"), http.StatusFound)
			return
		}
		code := q.Get("code")
		if code == "" || state == "" || u.app.account == nil {
			plainError()
			return
		}
		if err := u.app.account.finishSignIn(r.Context(), state, code); err != nil {
			logf("Sign-in did not complete: %v", err)
			plainError()
			return
		}
		u.app.afterSignIn()
		http.Redirect(w, r, u.homePath(""), http.StatusFound)
	})
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !auth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if u.app.syncer != nil && u.app.account != nil && u.app.account.signedIn() {
			go u.app.syncer.checkStatusIfStale(u.app.ctx, r.URL.Query().Get("refresh") == "1")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(u.app.uiStatus())
	})
	mux.HandleFunc("/api/signout", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !auth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		go u.app.signOut()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/folder", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !auth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		go u.app.chooseFolder()
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !auth(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body struct {
			RunWithWoW    *bool `json:"runWithWoW"`
			InGameChat    *bool `json:"inGameChat"`
			CombatLogSync *bool `json:"combatLogSync"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if body.RunWithWoW != nil {
			u.app.setRunWithWoW(*body.RunWithWoW)
		}
		if body.InGameChat != nil {
			u.app.setInGameChat(*body.InGameChat)
		}
		if body.CombatLogSync != nil {
			u.app.setCombatLogSync(*body.CombatLogSync)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(u.app.uiStatus())
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		base := u.base
		u.mu.Unlock()
		if base != "" {
			expectedHost := strings.TrimPrefix(base, "http://")
			if r.Host != expectedHost {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		if origin := r.Header.Get("Origin"); origin != "" && !strings.HasPrefix(origin, "http://127.0.0.1:") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (u *localUI) ensureBase() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.base != "" {
		return u.base
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		logf("Couldn't open local status page: %v", err)
		return ""
	}
	u.srv = &http.Server{Handler: u.handler()}
	u.base = "http://" + ln.Addr().String()
	go u.srv.Serve(ln)
	return u.base
}

func (u *localUI) open() {
	if base := u.ensureBase(); base != "" {
		openURL(base + u.homePath(""))
	}
}

func (u *localUI) openSignIn() {
	if base := u.ensureBase(); base != "" {
		openURL(fmt.Sprintf("%s/signin?t=%s", base, url.QueryEscape(u.token)))
	}
}

func (u *localUI) close() {
	u.mu.Lock()
	srv := u.srv
	u.srv, u.base = nil, ""
	u.mu.Unlock()
	if srv != nil {
		_ = srv.Shutdown(context.Background())
	}
}
