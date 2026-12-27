package main

import (
	_ "embed"
	"runtime"

	"fyne.io/systray"
)

var (
	//go:embed assets/tray-template.png
	trayTemplate []byte
	//go:embed assets/tray.ico
	trayIcon []byte
	//go:embed assets/warning-template.png
	warningTemplate []byte
	//go:embed assets/warning.ico
	warningIcon []byte
)

func (a *app) trayReady() {
	systray.SetTemplateIcon(trayTemplate, trayIcon)
	systray.SetTooltip("thott.bot")

	// The tray library cannot remove an item's icon, so a status that needs the player has its own item.
	status := systray.AddMenuItem("Waiting for WoW", "")
	status.Disable()
	alert := systray.AddMenuItem("", "")
	alert.SetTemplateIcon(warningTemplate, warningIcon)
	alert.Disable()
	alert.Hide()
	detail := systray.AddMenuItem("", "")
	detail.Disable()
	detail.Hide()
	installCodex := systray.AddMenuItem("Install the Codex CLI…", "")
	installCodex.Hide()
	installClaude := systray.AddMenuItem("Install the Claude Code CLI…", "")
	installClaude.Hide()
	openApp := systray.AddMenuItem("Open thott.bot App", "Open status and settings in your browser")
	var runWith *systray.MenuItem
	if autostartSupported {
		systray.AddSeparator()
		runWith = systray.AddMenuItemCheckbox("Run with WoW", "Starts and quits with WoW Forever", a.view().runWithWoW)
	}
	choose := systray.AddMenuItem("Choose WoW Folder…", "")
	choose.Hide()
	systray.AddSeparator()
	update := systray.AddMenuItem("Update", "")
	update.Hide()
	check := systray.AddMenuItem("Check for Updates…", "")
	github := systray.AddMenuItem("Source on GitHub", "")
	quitLabel := "Quit thott.bot App"
	if runtime.GOOS == "windows" {
		quitLabel = "Exit thott.bot App"
	}
	quit := systray.AddMenuItem(quitLabel, "")

	a.mu.Lock()
	a.show = func(v trayView) {
		status.SetTitle(v.status)
		alert.SetTitle(v.status)
		visible(status, !v.alert)
		visible(alert, v.alert)
		detail.SetTitle(v.detail)
		visible(detail, v.detail != "")
		visible(choose, v.choose)
		visible(installCodex, v.install)
		visible(installClaude, v.install)
		update.SetTitle(updateTitle(v))
		if v.updating == updateReady || v.updating == updateFailed {
			update.Enable()
		} else {
			update.Disable()
		}
		// On Windows, SetTitle, Enable and Disable put a hidden item back in the menu, so hide it last.
		visible(update, v.update != "")
		check.SetTitle(map[updateCheck]string{checkIdle: "Check for Updates…", checkRunning: "Checking for Updates…", checkUpToDate: "Up to Date"}[v.check])
		if v.check == checkIdle {
			check.Enable()
		} else {
			check.Disable()
		}
		if runWith != nil {
			if v.runWithWoW {
				runWith.Check()
			} else {
				runWith.Uncheck()
			}
		}
	}
	runWithWoW := autostartSupported && a.settings.RunWithWoW
	a.mu.Unlock()

	if !autostartSupported {
		// Remove any stale login item from older builds so macOS doesn't surface a Background Items banner.
		_ = setAutostart(false, "")
	}
	if runWithWoW && !a.fromWatch {
		a.startWatcher()
	}
	if !a.fromWatch {
		go a.openUI()
	}
	go a.loop()
	go a.checkUpdates()

	var runWithCh <-chan struct{}
	if runWith != nil {
		runWithCh = runWith.ClickedCh
	}
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-openApp.ClickedCh:
			go a.openUI()
		case <-runWithCh:
			a.setRunWithWoW(!a.view().runWithWoW)
		case <-choose.ClickedCh:
			go a.chooseFolder()
		case <-update.ClickedCh:
			a.mu.Lock()
			stage, url := a.updateStage, a.updateURL
			a.mu.Unlock()
			if stage == updateFailed {
				openURL(url)
			} else {
				go a.installUpdate(true)
			}
		case <-check.ClickedCh:
			a.requestUpdateCheck()
		case <-installCodex.ClickedCh:
			openURL(codexURL)
		case <-installClaude.ClickedCh:
			openURL(claudeURL)
		case <-github.ClickedCh:
			openURL(repoURL)
		case <-quit.ClickedCh:
			a.exit()
			return
		}
	}
}

func updateTitle(v trayView) string {
	switch v.updating {
	case updateDownloading:
		return "Downloading thott.bot " + v.update + "…"
	case updateReady:
		return "Install " + v.update + " and Restart"
	case updateInstalling:
		return "Installing thott.bot " + v.update + "…"
	default:
		return "Update Failed: Download " + v.update + " from GitHub…"
	}
}

func visible(item *systray.MenuItem, show bool) {
	if show {
		item.Show()
	} else {
		item.Hide()
	}
}
