package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/systray"
)

var version = "dev"

const fromWatchEnv = "THOTT_BOT_CHAT_FROM_WATCH"

func main() {
	dir := configDir()
	if dir == "" {
		fmt.Fprintln(os.Stderr, "thott.bot couldn't find your user settings folder. Set up a user profile before starting it.")
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintf(os.Stderr, "thott.bot couldn't open your settings folder: %v\n", err)
		return
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		fmt.Fprintf(os.Stderr, "thott.bot couldn't protect your settings folder: %v\n", err)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--watch" {
		runWatcher()
		return
	}
	release, ok := lockFile(filepath.Join(configDir(), "tray.lock"), os.Getenv(handoffEnv) == "1")
	if !ok {
		return
	}
	defer release()
	openLog("")
	movedFrom := os.Getenv(movedFromEnv)
	os.Unsetenv(handoffEnv)
	os.Unsetenv(movedFromEnv)
	s := loadSettings()
	if exe, from, err := placeApp(&s); err != nil {
		logf("Couldn't move thott.bot to the folder for apps: %v", err)
	} else if exe != "" {
		err := launchApp(exe, movedFromEnv+"="+from)
		if err == nil {
			logf("Moved thott.bot to %s; opening it there", exe)
			return
		}
		logf("Couldn't open %s: %v", exe, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &app{
		ctx: ctx, cancel: cancel, loopDone: make(chan struct{}),
		fromWatch: os.Getenv(fromWatchEnv) == "1", settings: s, leftovers: leftovers(movedFrom),
		rescan: make(chan struct{}, 1), checkNow: make(chan struct{}, 1), origins: map[string]string{},
	}
	a.account = newAccountStore(a.publish)
	a.syncer = newSyncer(a.account, func() {
		a.mu.Lock()
		sess := a.sess
		a.mu.Unlock()
		if sess != nil {
			sess.notifySynced()
		}
		a.publish()
	})
	a.prices = newPriceSyncer(a.account, s.Market, a.saveMarket)
	a.combatLogs = newCombatLogSyncer(a.account, a.publish)
	a.combatLogs.onUploaded = a.clearCombatLogReload
	a.combatLogs.onLogVersion = a.clearCombatLogReload
	a.combatLogs.setPendingDir(filepath.Join(configDir(), "pending-logs"), a.combatLogActive())
	a.account.onSignOut = func() {
		a.syncer.reset()
		a.prices.reset()
		a.syncCombatLog(false, true)
		a.publish()
	}
	a.syncer.onMarket = a.prices.setMarket
	a.syncer.onSavedVarsWritten = a.onSavedVarsWritten
	a.ui = newLocalUI(a)
	go a.prices.run(ctx)
	uploadCtx, cancelUpload := context.WithCancel(context.Background())
	uploadDone := make(chan struct{})
	go func() {
		a.combatLogs.runUploader(uploadCtx)
		close(uploadDone)
	}()
	a.stopCombatUpload = func() {
		cancelUpload()
		<-uploadDone
	}
	if a.account.signedIn() {
		go a.syncer.checkStatus(ctx)
	}
	if s.InGameChat != nil && *s.InGameChat {
		go a.refreshCLIStatus()
	}
	a.exit = a.requestQuit
	os.Unsetenv(fromWatchEnv)
	logf("thott.bot %s started (%s)", version, map[bool]string{true: "opened with WoW", false: "opened by hand"}[a.fromWatch])
	// Shut down after the tray loop returns, not in an exit callback. On macOS the tray library does not call the
	// exit callback for Quit. On Windows it calls it while the process exits.
	systray.Run(a.trayReady, nil)
	a.shutdown()
}

type app struct {
	ctx       context.Context
	cancel    context.CancelFunc
	loopDone  chan struct{}
	exit      func()
	fromWatch bool
	rescan    chan struct{}
	checkNow  chan struct{}
	origins   map[string]string
	// removeErrs is used only by removeLeftovers, on the loop goroutine.
	removeErrs map[string]string

	mu          sync.Mutex
	settings    settings
	wowDir      string
	running     bool
	restart     bool
	sess             *session
	stopSess         func()
	stopSync         func()
	stopLogSync      func()
	combatLogWatchMu      sync.Mutex
	stopCombatLogs        func(bool)
	combatLogWatchDir     string
	stopCombatUpload      func()
	combatLogCfgActive    bool
	combatLogCfgKnown     bool
	combatLogCfgWrittenAt time.Time
	combatLogWoWState     bool
	combatLogReload       bool
	combatLogDrain        time.Duration
	account          *accountStore
	syncer         *syncer
	prices         *priceSyncer
	combatLogs     *combatLogSyncer
	ui             *localUI
	problem     string
	folderErr   string
	findAgent   func(string) string
	cliChecked  bool
	cliCheckAt  time.Time
	cliProblem  string
	updateVer   string
	updateURL   string
	updateStage updateStage
	staged      string
	stageDir    string
	leftovers   []string
	checking    updateCheck
	show        func(trayView)
	shown       trayView
}

type trayView struct {
	status, detail, update string
	alert                  bool
	choose, runWithWoW     bool
	install                bool
	signedIn               bool
	check                  updateCheck
	updating               updateStage
}

func (a *app) loop() {
	defer close(a.loopDone)
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		if a.ctx.Err() != nil {
			return
		}
		a.poll()
		a.removeLeftovers()
		a.installWhenIdle()
		select {
		case <-a.ctx.Done():
			return
		case <-tick.C:
		case <-a.rescan:
		}
	}
}

func (a *app) poll() {
	a.mu.Lock()
	dir, saved := a.wowDir, a.settings.WowDir
	a.mu.Unlock()
	if dir == "" {
		if dir = resolveWowDir(saved); dir == "" {
			a.publish()
			return
		}
		logf("WoW folder: %s", dir)
		a.mu.Lock()
		a.wowDir = dir
		a.folderErr = ""
		a.mu.Unlock()
		a.startSyncWatcher(dir)
		if !wowRunning(dir) {
			a.install(dir)
		}
		if a.prices != nil {
			a.prices.setWowDir(dir)
		}
		a.reconcileCombatLog(dir, false)
	}
	running := wowRunning(dir)
	a.mu.Lock()
	was := a.running
	a.running = running
	a.mu.Unlock()
	switch {
	case running && !was:
		logf("World of Warcraft started")
		withChat := a.chatEnabled(dir)
		if installNeededFor(dir, withChat) {
			logf("The addon, its payload file, or its slot and bit addons are missing or outdated; restart WoW to finish setup")
			a.mu.Lock()
			a.restart = true
			a.mu.Unlock()
			a.writeAppPayload(dir, "restart", restartNote)
		} else if withChat {
			a.startSession(dir)
		} else {
			a.startLogSync(dir)
		}
		a.onWowStartedCombatLog(dir)
	case !running && was:
		logf("World of Warcraft exited")
		a.stopSession()
		a.stopLogSyncWatcher()
		a.onWowExitedCombatLog()
		if a.syncer != nil {
			go a.syncer.scanSavedVariables(a.ctx, dir)
		}
		a.mu.Lock()
		a.restart = false
		a.mu.Unlock()
		a.install(dir)
		if !a.chatEnabled(dir) {
			a.writeAppPayload(dir, "offline", offlineNote)
		}
		a.mu.Lock()
		quitWithWoW := autostartSupported && a.settings.RunWithWoW
		a.mu.Unlock()
		if quitWithWoW {
			if a.combatLogs != nil {
				a.combatLogs.drain(a.combatLogDrainTimeout())
			}
			logf("Quitting because Run with WoW is on")
			a.installUpdate(false)
			a.exit()
		}
	}
	if dir != "" && a.chatEnabled(dir) {
		a.refreshCLIStatusIfStale()
	}
	if dir != "" {
		a.reconcileCombatLog(dir, running)
	}
	a.publish()
}

func (a *app) agentFinder() func(string) string {
	a.mu.Lock()
	fn := a.findAgent
	a.mu.Unlock()
	if fn != nil {
		return fn
	}
	return findInstalled
}

func (a *app) refreshCLIStatus() {
	find := a.agentFinder()
	problem := ""
	if find("codex") == "" && find("claude") == "" && !anyACPInstalled(find) {
		problem = "No AI CLI found. Install the Codex CLI, Claude Code CLI, or another compatible AI CLI."
	}
	a.mu.Lock()
	changed := !a.cliChecked || a.cliProblem != problem
	a.cliChecked = true
	a.cliCheckAt = time.Now()
	a.cliProblem = problem
	a.mu.Unlock()
	if changed {
		a.publish()
	}
}

func (a *app) refreshCLIStatusIfStale() {
	a.mu.Lock()
	if a.sess != nil || (a.cliChecked && time.Since(a.cliCheckAt) < 30*time.Second) {
		a.mu.Unlock()
		return
	}
	a.cliCheckAt = time.Now()
	a.mu.Unlock()
	go a.refreshCLIStatus()
}

func (a *app) combatLogEnabled() bool {
	a.mu.Lock()
	choice := a.settings.CombatLogSync
	a.mu.Unlock()
	if choice != nil {
		return *choice
	}
	return false
}

func (a *app) combatLogActive() bool {
	return a.combatLogEnabled() && a.account != nil && a.account.signedIn()
}

func (a *app) combatLogDrainTimeout() time.Duration {
	if a.combatLogDrain > 0 {
		return a.combatLogDrain
	}
	return combatLogDrainTimeout
}

func (a *app) clearCombatLogReload() {
	a.mu.Lock()
	changed := a.combatLogReload || a.combatLogWoWState != a.combatLogCfgActive
	a.combatLogReload = false
	a.combatLogWoWState = a.combatLogCfgActive
	a.mu.Unlock()
	if changed {
		a.publish()
	}
}

func (a *app) onSavedVarsWritten(at time.Time) {
	a.mu.Lock()
	cleared := a.running && a.combatLogReload && at.After(a.combatLogCfgWrittenAt)
	if cleared {
		a.combatLogReload = false
		a.combatLogWoWState = a.combatLogCfgActive
	}
	a.mu.Unlock()
	if cleared {
		a.publish()
	}
}

func (a *app) onWowStartedCombatLog(dir string) {
	a.combatLogWatchMu.Lock()
	defer a.combatLogWatchMu.Unlock()
	a.mu.Lock()
	if a.wowDir != dir {
		a.mu.Unlock()
		return
	}
	a.combatLogWoWState = a.combatLogCfgActive
	a.combatLogReload = false
	a.mu.Unlock()
	if a.combatLogActive() && dir != "" {
		a.startCombatLogWatcherLocked(dir)
	}
}

func (a *app) onWowExitedCombatLog() {
	a.combatLogWatchMu.Lock()
	defer a.combatLogWatchMu.Unlock()
	a.stopCombatLogWatcherLocked(true)
	a.mu.Lock()
	a.combatLogReload = false
	a.combatLogWoWState = a.combatLogCfgActive
	a.mu.Unlock()
}

func (a *app) syncCombatLog(flushOnStop, resetSyncer bool) {
	a.combatLogWatchMu.Lock()
	defer a.combatLogWatchMu.Unlock()
	a.mu.Lock()
	dir, running := a.wowDir, a.running
	a.mu.Unlock()
	a.syncCombatLogLocked(dir, running, flushOnStop, resetSyncer)
}

func (a *app) syncCombatLogAfterInstall(dir string) {
	a.combatLogWatchMu.Lock()
	defer a.combatLogWatchMu.Unlock()
	a.mu.Lock()
	if a.wowDir != dir {
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	want := a.combatLogActive()
	if err := writeCombatLogConfig(dir, want); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			logf("Couldn't write CombatLogConfig.lua: %v", err)
		}
		return
	}
	a.mu.Lock()
	if a.wowDir != dir {
		a.mu.Unlock()
		return
	}
	a.combatLogCfgActive = want
	a.combatLogCfgKnown = true
	a.combatLogCfgWrittenAt = time.Now()
	if !a.running {
		a.combatLogWoWState = want
		a.combatLogReload = false
	} else {
		a.combatLogReload = want != a.combatLogWoWState
	}
	a.mu.Unlock()
}

// reconcileCombatLog keeps CombatLogConfig.lua and the folder watcher aligned with both
// the Combat Logs switch and current sign-in state.
func (a *app) reconcileCombatLog(dir string, running bool) {
	if dir == "" {
		return
	}
	a.combatLogWatchMu.Lock()
	defer a.combatLogWatchMu.Unlock()
	a.mu.Lock()
	if a.wowDir != dir {
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	a.syncCombatLogLocked(dir, running, false, false)
}

func (a *app) syncCombatLogLocked(dir string, running bool, flushOnStop bool, resetSyncer bool) {
	want := a.combatLogActive()
	if resetSyncer {
		a.stopCombatLogWatcherLocked(flushOnStop)
		if a.combatLogs != nil {
			a.combatLogs.reset()
			a.combatLogs.clearDirStats()
		}
	}

	a.mu.Lock()
	cfgActive, cfgKnown := a.combatLogCfgActive, a.combatLogCfgKnown
	a.mu.Unlock()

	stateChanged := !cfgKnown || want != cfgActive
	if dir != "" && stateChanged {
		if err := writeCombatLogConfig(dir, want); err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				logf("Couldn't write CombatLogConfig.lua: %v", err)
			}
		} else {
			a.mu.Lock()
			a.combatLogCfgActive = want
			a.combatLogCfgKnown = true
			a.combatLogCfgWrittenAt = time.Now()
			if !running {
				a.combatLogWoWState = want
				a.combatLogReload = false
			} else {
				a.combatLogReload = want != a.combatLogWoWState
			}
			a.mu.Unlock()
		}
	} else if dir == "" && !want {
		a.mu.Lock()
		a.combatLogCfgActive = false
		a.combatLogReload = false
		a.mu.Unlock()
	}

	if want {
		if dir != "" {
			if running {
				a.mu.Lock()
				watching := a.stopCombatLogs != nil && a.combatLogWatchDir == dir
				a.mu.Unlock()
				if !watching {
					a.startCombatLogWatcherLocked(dir)
				}
			} else {
				a.stopCombatLogWatcherLocked(true)
				if a.combatLogs != nil {
					if stateChanged {
						go a.combatLogs.refreshDirStats(dir, true)
					} else if a.combatLogs.dirStatsDue() {
						go a.combatLogs.refreshDirStats(dir, false)
					}
				}
			}
		}
	} else {
		a.stopCombatLogWatcherLocked(flushOnStop)
		if a.combatLogs != nil && !resetSyncer {
			if stateChanged || a.combatLogs.hasPending() {
				a.combatLogs.clearPending()
			}
			b, cnt := a.combatLogs.dirStats()
			if stateChanged || b != 0 || cnt != 0 {
				a.combatLogs.clearDirStats()
			}
		}
	}
}

func (a *app) setCombatLogSync(on bool) {
	a.mu.Lock()
	prev := a.settings.CombatLogSync
	a.settings.CombatLogSync = &on
	s := a.settings
	a.mu.Unlock()
	if err := saveSettings(s); err != nil {
		logf("Couldn't save Combat logs setting: %v", err)
		a.mu.Lock()
		a.settings.CombatLogSync = prev
		a.mu.Unlock()
		a.publish()
		return
	}
	a.syncCombatLog(false, false)
	a.publish()
}

func (a *app) chatEnabled(_ string) bool {
	a.mu.Lock()
	choice := a.settings.InGameChat
	a.mu.Unlock()
	return choice != nil && *choice
}

func (a *app) setInGameChat(on bool) {
	a.mu.Lock()
	a.settings.InGameChat = &on
	s, dir, running := a.settings, a.wowDir, a.running
	a.mu.Unlock()
	if err := saveSettings(s); err != nil {
		logf("Couldn't save In-game chat setting: %v", err)
		return
	}
	if on {
		go a.refreshCLIStatus()
	}
	if dir != "" {
		if !running {
			a.install(dir)
		} else if on {
			if installNeededFor(dir, true) {
				a.mu.Lock()
				a.restart = true
				a.mu.Unlock()
				a.writeAppPayload(dir, "restart", restartNote)
			} else {
				a.stopLogSyncWatcher()
				a.startSession(dir)
			}
		} else {
			a.stopSession()
			if !installNeededFor(dir, false) {
				a.mu.Lock()
				a.restart = false
				a.mu.Unlock()
			}
			a.startLogSync(dir)
		}
	}
	a.publish()
}

func (a *app) uiStatus() uiStatus {
	v := a.view()
	a.mu.Lock()
	dir, running, restart, prob, folderErr := a.wowDir, a.running, a.restart, a.problem, a.folderErr
	sess, cliProblem := a.sess, a.cliProblem
	a.mu.Unlock()
	chars := []syncedCharacterSummary{}
	lastSyncedName, lastSyncedAt, syncErr, offline := "", int64(0), "", false
	acct := accountStatus{BattlenetAvailable: true}
	bn := battlenetUIState{Available: true, Phase: "unlinked"}
	if a.syncer != nil {
		chars = a.syncer.characters()
		lastSyncedName, lastSyncedAt, syncErr, offline = a.syncer.syncDetails()
		acct, bn = a.syncer.accountSummary()
	}
	authErr := ""
	if a.account != nil {
		authErr = a.account.authError()
	}
	pricesMarket, pricesAsOf, pricesErr := "", "", ""
	if a.prices != nil {
		pricesMarket, pricesAsOf, pricesErr = a.prices.status()
	}
	var lastCombatLog *syncedCombatLogSummary
	combatLogErr := ""
	var combatLogDirBytes int64
	combatLogFileCount := 0
	combatLogSync := a.combatLogEnabled()
	a.mu.Lock()
	combatLogReload := a.combatLogReload && a.running
	a.mu.Unlock()
	if a.combatLogs != nil {
		lastCombatLog, _, combatLogErr = a.combatLogs.status()
		if combatLogSync && v.signedIn {
			combatLogDirBytes, combatLogFileCount = a.combatLogs.dirStats()
		}
	}
	inGameChat := dir != "" && a.chatEnabled(dir)
	addonConnected := false
	chatStatus, chatProblem := "", ""
	chatThreads := 0
	if sess != nil {
		sv := sess.view()
		if !sv.hello.IsZero() {
			addonConnected = true
			chatThreads = sv.threads
			chatStatus = fmt.Sprintf("%d %s", sv.threads, map[bool]string{true: "chat", false: "chats"}[sv.threads == 1])
		}
		if sv.codex == "missing" && !sv.claude && !sv.acp {
			if sv.claudeInstalled {
				chatProblem = "Sign in to the Claude Code CLI in your terminal."
			} else {
				chatProblem = "No AI CLI found. Install the Codex CLI, Claude Code CLI, or another compatible AI CLI."
			}
		} else if sv.codex == "signed-out" && !sv.claude && !sv.acp {
			chatProblem = "Sign in to the Codex CLI in your terminal."
		}
	} else if inGameChat {
		chatProblem = cliProblem
	}
	return uiStatus{
		WowDir:          dir,
		FolderError:     folderErr,
		SignedIn:        v.signedIn,
		AuthError:       authErr,
		Account:         acct.Account,
		Email:           acct.Email,
		Plan:            acct.Plan,
		AccountDeleting: acct.Deleting,
		BattlenetLinked: bn.Linked,
		Battlenet:       bn,
		Running:         running,
		AddonConnected:  addonConnected,
		Restart:         restart,
		Offline:         offline,
		SetupError:      prob,
		SyncError:       syncErr,
		Error:           firstOf(prob, syncErr),
		RunWithWoW:          v.runWithWoW,
		RunWithWoWAvailable: autostartSupported,
		InGameChat:      inGameChat,
		CombatLogSync:      combatLogSync,
		CombatLogReload:    combatLogReload,
		LastCombatLog:      lastCombatLog,
		CombatLogError:     combatLogErr,
		CombatLogDirBytes:  combatLogDirBytes,
		CombatLogFileCount: combatLogFileCount,
		ChatStatus:      chatStatus,
		ChatThreads:     chatThreads,
		ChatProblem:     chatProblem,
		LastSyncedName:  lastSyncedName,
		LastSyncedAt:    lastSyncedAt,
		PricesMarket:    pricesMarket,
		PricesAsOf:      pricesAsOf,
		PricesError:     pricesErr,
		Characters:      chars,
	}
}

func (a *app) openUI() {
	if a.ui != nil {
		a.ui.open()
	}
}

func (a *app) saveMarket(market string) {
	a.mu.Lock()
	if a.settings.Market == market {
		a.mu.Unlock()
		return
	}
	a.settings.Market = market
	s := a.settings
	a.mu.Unlock()
	_ = saveSettings(s)
}

func (a *app) install(dir string) {
	done, err := installFor(dir, a.chatEnabled(dir))
	for _, d := range done {
		logf("Setup: %s", d)
	}
	if err == nil {
		if a.prices != nil {
			a.prices.setWowDir(dir)
			// Only wipe the ETag and force an immediate price download when PricesData.lua is missing or still the empty stub.
			pricesPath := filepath.Join(addOnsDir(dir), "thott-bot-chat", "PricesData.lua")
			if info, statErr := os.Stat(pricesPath); statErr != nil || info.IsDir() || info.Size() <= 120 {
				a.prices.resetETag()
			}
		}
		a.syncCombatLogAfterInstall(dir)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.problem = ""
	if err != nil {
		logf("Setup failed: %v", err)
		if runtime.GOOS == "darwin" && errors.Is(err, os.ErrPermission) {
			a.problem = "macOS blocked updating WoW addons. Allow thott.bot in System Settings → Privacy & Security → App Management."
		} else {
			a.problem = "Setup failed: " + err.Error()
		}
	}
}

// writeAppPayload writes the payload while no session runs. Only an installed addon reads the payload, so the app
// does not create a missing file.
func (a *app) writeAppPayload(dir, codex, note string) {
	path := payloadPath(dir)
	if !isFile(path) {
		return
	}
	w := &payloadWriter{path: path}
	if _, err := w.write(payload{V: protocolVersion, Helper: version, Codex: codex, Note: note}, time.Now()); err != nil {
		logf("Couldn't write the %s payload: %v", codex, err)
		a.mu.Lock()
		a.problem = "Couldn't write the payload: " + oneLine(err.Error())
		a.mu.Unlock()
	}
}

func (a *app) startSession(dir string) {
	a.stopSession()
	ctx, cancel := context.WithCancel(a.ctx)
	s := newSession(dir, a.origins, a.publish)
	if a.syncer != nil {
		s.onSync = func(raw []byte) {
			go a.syncer.uploadRaw(ctx, raw)
		}
		s.syncedAt = func() int64 {
			_, at, _, _ := a.syncer.syncDetails()
			return at
		}
	}
	done := make(chan struct{})
	go func() {
		s.run(ctx)
		close(done)
	}()
	a.mu.Lock()
	a.sess, a.stopSess = s, func() { cancel(); <-done }
	a.mu.Unlock()
}

func (a *app) startSyncWatcher(dir string) {
	if a.syncer == nil {
		return
	}
	a.stopSyncWatcher()
	ctx, cancel := context.WithCancel(a.ctx)
	done := make(chan struct{})
	go func() {
		a.syncer.watchSavedVariables(ctx, dir)
		close(done)
	}()
	a.mu.Lock()
	a.stopSync = func() { cancel(); <-done }
	a.mu.Unlock()
}

func (a *app) stopSyncWatcher() {
	a.mu.Lock()
	stop := a.stopSync
	a.stopSync = nil
	a.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (a *app) startLogSync(dir string) {
	if a.syncer == nil {
		return
	}
	a.stopLogSyncWatcher()
	ctx, cancel := context.WithCancel(a.ctx)
	done := make(chan struct{})
	go func() {
		watchLog(ctx, logPath(dir), nil, func(raw []byte) {
			go a.syncer.uploadRaw(ctx, raw)
		})
		close(done)
	}()
	a.mu.Lock()
	a.stopLogSync = func() { cancel(); <-done }
	a.mu.Unlock()
}

func (a *app) stopLogSyncWatcher() {
	a.mu.Lock()
	stop := a.stopLogSync
	a.stopLogSync = nil
	a.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (a *app) startCombatLogWatcher(dir string) {
	a.combatLogWatchMu.Lock()
	defer a.combatLogWatchMu.Unlock()
	a.startCombatLogWatcherLocked(dir)
}

func (a *app) startCombatLogWatcherLocked(dir string) {
	if a.combatLogs == nil {
		return
	}
	a.stopCombatLogWatcherLocked(true)
	ctx, cancel := context.WithCancel(context.Background())
	var flushOnStop atomic.Bool
	done := make(chan struct{})
	ready := make(chan struct{})
	go func() {
		a.combatLogs.watch(ctx, dir, &flushOnStop, ready)
		close(done)
	}()
	<-ready
	a.mu.Lock()
	a.combatLogWatchDir = dir
	a.stopCombatLogs = func(flush bool) {
		flushOnStop.Store(flush)
		cancel()
		<-done
	}
	a.mu.Unlock()
}

func (a *app) stopCombatLogWatcher(flush bool) {
	a.combatLogWatchMu.Lock()
	defer a.combatLogWatchMu.Unlock()
	a.stopCombatLogWatcherLocked(flush)
}

func (a *app) stopCombatLogWatcherLocked(flush bool) {
	a.mu.Lock()
	stop := a.stopCombatLogs
	a.stopCombatLogs = nil
	a.combatLogWatchDir = ""
	a.mu.Unlock()
	if stop != nil {
		stop(flush)
	}
}

func (a *app) signIn() {
	if a.ui != nil {
		a.ui.openSignIn()
	}
}

func (a *app) afterSignIn() {
	a.mu.Lock()
	dir, running := a.wowDir, a.running
	a.mu.Unlock()
	if a.syncer != nil {
		baseCtx := a.ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		// Fetch account & Battle.net status before redirecting back so already-linked players
		// never see a brief "Link Battle.net" button flash and disappear.
		statusCtx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
		a.syncer.checkStatus(statusCtx)
		timedOut := statusCtx.Err() != nil
		cancel()
		if timedOut && baseCtx.Err() == nil {
			go a.syncer.checkStatus(baseCtx)
		}
		if dir != "" {
			go a.syncer.scanSavedVariables(baseCtx, dir)
		}
	}
	if a.prices != nil {
		a.prices.trigger()
	}
	if dir != "" {
		a.reconcileCombatLog(dir, running)
	}
	a.publish()
}

func (a *app) signOut() {
	if a.account != nil {
		a.account.signOut()
	}
	a.publish()
}

func (a *app) stopSession() {
	a.mu.Lock()
	stop := a.stopSess
	a.sess, a.stopSess = nil, nil
	a.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (a *app) view() trayView {
	a.mu.Lock()
	defer a.mu.Unlock()
	v := trayView{update: a.updateVer, updating: a.updateStage, runWithWoW: autostartSupported && a.settings.RunWithWoW, detail: a.problem, check: a.checking}
	if a.account != nil {
		v.signedIn = a.account.signedIn()
	}
	syncCount, _, syncErr := 0, time.Time{}, ""
	if a.syncer != nil {
		syncCount, _, syncErr = a.syncer.status()
	}
	syncSummary := func() string {
		if syncErr != "" {
			return syncErr
		}
		if v.signedIn && syncCount > 0 {
			return fmt.Sprintf("Synced %d %s", syncCount, map[bool]string{true: "character", false: "characters"}[syncCount == 1])
		}
		return ""
	}
	switch {
	case a.wowDir == "":
		v.status, v.choose, v.alert = "WoW folder needed", true, true
	case a.restart:
		v.status, v.alert = "WoW restart needed", true
	case a.sess == nil && a.running:
		if v.signedIn {
			v.status = "Connected"
			v.detail = firstOf(a.problem, syncSummary())
		} else {
			v.status = "Signed out"
		}
	case a.sess == nil:
		v.status = "Waiting for WoW"
		v.detail = firstOf(a.problem, syncSummary())
	default:
		sv := a.sess.view()
		switch {
		case sv.codex == "missing" && !sv.claude && !sv.acp:
			if v.signedIn {
				v.status = "Connected"
			} else if sv.claudeInstalled {
				v.status, v.alert = "Claude Code CLI signed out", true
			} else {
				v.status, v.install, v.alert = "No supported CLI found", true, true
			}
		case sv.codex == "signed-out" && !sv.claude && !sv.acp:
			v.status, v.alert = "Codex CLI signed out", true
		case sv.hello.IsZero():
			v.status = "Waiting for the addon"
		default:
			v.status = "Connected"
		}
		v.detail = firstOf(a.problem, sv.problem)
		if v.detail == "" && !sv.hello.IsZero() {
			v.detail = fmt.Sprintf("%d %s", sv.threads, map[bool]string{true: "chat", false: "chats"}[sv.threads == 1])
			if s := syncSummary(); s != "" {
				v.detail += " · " + s
			}
		} else if v.detail == "" {
			v.detail = syncSummary()
		}
	}
	return v
}

func (a *app) publish() {
	v := a.view()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.show != nil && v != a.shown {
		a.shown = v
		a.show(v)
	}
}

func (a *app) setRunWithWoW(on bool) {
	if !autostartSupported {
		return
	}
	a.mu.Lock()
	a.settings.RunWithWoW = on
	s := a.settings
	a.mu.Unlock()
	if err := saveSettings(s); err != nil {
		logf("Couldn't save settings: %v", err)
		a.mu.Lock()
		a.settings.RunWithWoW = !on
		a.problem = "Couldn't save Run with WoW: " + oneLine(err.Error())
		a.mu.Unlock()
		a.publish()
		return
	}
	if on {
		a.startWatcher()
	} else if err := setAutostart(false, ""); err != nil {
		logf("Couldn't remove the login item: %v", err)
		a.mu.Lock()
		a.problem = "Couldn't remove the login item: " + oneLine(err.Error())
		a.mu.Unlock()
	} else {
		logf("Run with WoW is off")
	}
	a.publish()
}

func (a *app) startWatcher() {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err == nil {
		err = setAutostart(true, exe)
	}
	if err != nil {
		logf("Couldn't turn on Run with WoW: %v", err)
		a.mu.Lock()
		a.settings.RunWithWoW = false
		a.problem = "Couldn't turn on Run with WoW: " + oneLine(err.Error())
		s := a.settings
		a.mu.Unlock()
		if err := saveSettings(s); err != nil {
			logf("Couldn't save settings: %v", err)
		}
		return
	}
	cmd := exec.Command(exe, "--watch")
	if err := startDetached(cmd); err != nil {
		logf("Couldn't start the watcher: %v", err)
		a.mu.Lock()
		a.problem = "Couldn't start Run with WoW: " + oneLine(err.Error())
		a.mu.Unlock()
		return
	}
	go cmd.Wait()
	logf("Run with WoW is on: %s --watch starts at login", exe)
}

func (a *app) chooseFolder() {
	path, err := chooseFolder()
	if err != nil {
		logf("No folder chosen: %v", err)
		return
	}
	dir := normalizeChoice(path)
	if dir == "" {
		logf("%s isn't a World of Warcraft Forever folder", path)
		a.mu.Lock()
		a.folderErr = "WoW Forever isn't in that folder. Choose your World of Warcraft or _forever_ folder."
		a.mu.Unlock()
		a.publish()
		return
	}
	logf("Player chose %s", dir)
	a.stopSession()
	a.stopSyncWatcher()
	a.stopLogSyncWatcher()
	a.leaveRestart()
	a.combatLogWatchMu.Lock()
	a.stopCombatLogWatcherLocked(true)
	if a.combatLogs != nil {
		a.combatLogs.clearDirStats()
	}
	a.mu.Lock()
	oldDir := a.wowDir
	a.settings.WowDir, a.wowDir, a.running, a.restart, a.combatLogCfgActive, a.combatLogCfgKnown, a.combatLogCfgWrittenAt, a.combatLogWoWState, a.combatLogReload, a.problem, a.folderErr = dir, "", false, false, false, false, time.Time{}, false, false, "", ""
	s := a.settings
	a.mu.Unlock()
	if oldDir != "" && oldDir != dir {
		_ = writeCombatLogConfig(oldDir, false)
	}
	a.combatLogWatchMu.Unlock()
	if err := saveSettings(s); err != nil {
		logf("Couldn't save settings: %v", err)
	}
	select {
	case a.rescan <- struct{}{}:
	default:
	}
}

// Do not touch the tray after this. On macOS a menu call then blocks, because the main thread stopped.
func (a *app) requestQuit() {
	a.mu.Lock()
	a.show = nil
	a.mu.Unlock()
	systray.Quit()
}

func (a *app) shutdown() {
	logf("Quitting")
	if a.cancel != nil {
		a.cancel()
	}
	if a.loopDone != nil {
		<-a.loopDone
	}
	a.stopCombatLogWatcher(true)
	if a.combatLogs != nil {
		a.combatLogs.drain(a.combatLogDrainTimeout())
	}
	a.mu.Lock()
	stopUpload := a.stopCombatUpload
	a.stopCombatUpload = nil
	a.mu.Unlock()
	if stopUpload != nil {
		stopUpload()
	}
	a.stopSession()
	a.stopSyncWatcher()
	a.stopLogSyncWatcher()
	a.leaveRestart()
}

// leaveRestart replaces the restart notice when the app stops watching a running WoW. A WoW restart without the app
// does not update the addon.
func (a *app) leaveRestart() {
	a.mu.Lock()
	restart, dir := a.restart, a.wowDir
	a.mu.Unlock()
	if restart {
		a.writeAppPayload(dir, "offline", offlineNote)
	}
}
