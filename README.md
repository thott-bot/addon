<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset=".github/media/mark-dark.svg">
  <img src=".github/media/mark-light.svg" width="88" alt="thott.bot">
</picture>

# thott.bot

**Live character sync, live auction prices, automatic combat logs and optional in-game AI chat for World of Warcraft: Forever.**

[![Latest release](https://img.shields.io/github/v/release/thott-bot/addon?label=release&style=flat-square&labelColor=15161c&color=9db8ff)](https://github.com/thott-bot/addon/releases/latest)
[![CurseForge](https://img.shields.io/badge/CurseForge-thott.bot-f16436?style=flat-square&labelColor=15161c)](https://www.curseforge.com/wow/addons/thott-bot)
[![License: GPL-3.0](https://img.shields.io/badge/license-GPL--3.0-9db8ff?style=flat-square&labelColor=15161c)](LICENSE)
[![Windows and macOS](https://img.shields.io/badge/platform-Windows%20%7C%20macOS-9db8ff?style=flat-square&labelColor=15161c)](#get-started)

<a href="https://thott.bot/addon"><img src=".github/media/addon.avif" width="100%" alt="thott.bot in WoW Forever: an in-game AI conversation that links legendary items, with their tooltips."></a>

**[Download for Windows](https://github.com/thott-bot/addon/releases/latest/download/thott.bot-Windows.zip)** · **[Download for macOS](https://github.com/thott-bot/addon/releases/latest/download/thott.bot-macOS.dmg)** · **[CurseForge](https://www.curseforge.com/wow/addons/thott-bot)** · **[thott.bot MCP](https://thott.bot/ai)**

</div>

---

The thott.bot app and addon connect World of Warcraft: Forever to thott.bot while you play. Keep your characters synced live, see live auction house prices right on your item tooltips, optionally auto-sync dungeon and raid combat logs for 3D/4D fight replays, and chat with your AI inside the game without leaving Azeroth.

## What It Does

- **Live Character Sync:** Syncs your equipped gear, talents, bags, bank, mail, active auctions, gold, quests, professions and raid lockouts to thott.bot as you play, so your AI knows what you actually have right now instead of waiting for Blizzard's Armory logout update.
- **Live Auction House Prices:** Adds buyout price, stack total, listed count, 24h or 7d price history, vendor checks and disenchant value directly to in-game item tooltips across every WoW Forever auction house, refreshed automatically without scanning.
- **Automatic Combat Logs (Optional):** Turn on **Combat Logs** in the thott.bot app to record dungeon and raid pulls automatically and sync them to [thott.bot/logs](https://thott.bot/logs) for 3D fight replays and AI raid analysis. Your `WoW/Logs/` folder stays strictly read-only — the app never deletes or modifies your log files, and the addon never stops logging started by you or another addon.
- **In-Game Chat (Optional):** Turn on **In-Game Chat** in the thott.bot app to talk to Codex, Claude Code, Hermes, Gemini, Copilot, OpenCode, or any ACP-compatible AI CLI from inside WoW with `/tb`. No `/reload` after every message, no screen reading, and no memory reading.

## How It Works

A lightweight background app sits in your Mac menu bar or Windows system tray and manages the addon automatically:

- **Auction Prices and Character Sync** work out of the box with a single small addon. The app pulls live auction prices automatically and uploads character snapshots while you play and when you log out.
- **In-Game Chat** is opt-in. When you turn it on, the app installs lightweight helper channels in your AddOns list so messages pass live between the game and your AI CLI without screen reading, memory reading or `/reload`. Collapse the group once in the AddOns list and you never have to think about it.
- The app opens its setup and status page in your browser on `127.0.0.1` (localhost only, guarded by a per-launch random token).

## Better with thott.bot

Connect the [thott.bot MCP](https://thott.bot/ai) to ChatGPT, Claude, Codex, Claude Code or any MCP-compatible AI so every answer about WoW Forever stays current to the minute, with every build, hotfix, blue post, auction price, WoWSims combat sim and 3D combat log replay straight from the game's files.

To connect the Claude Code CLI:

```sh
claude mcp add --transport http --scope user thott https://mcp.thott.bot/mcp
```

To connect the Codex CLI:

```sh
codex mcp add thott --url https://mcp.thott.bot/mcp
```

Or paste this into your AI and let it set things up:

```text
Set up thott.bot so you can answer my WoW Forever questions. Here's how: https://thott.bot/llms.txt
```

Connecting is free, and works with any AI that supports MCP: [thott.bot/ai](https://thott.bot/ai).

## Get Started

1. Download and open the **thott.bot** app for **macOS 12 Monterey or later** or **Windows**.
2. The app finds your WoW Forever folder, installs the addon, and opens its setup page in your browser.
3. Sign in to **thott.bot** in the app (free account) to turn on live character sync and live auction prices.
4. *(Optional)* Turn on **In-Game Chat** if you want to chat with the [Codex CLI](https://learn.chatgpt.com/docs/codex/cli), the [Claude Code CLI](https://code.claude.com/docs/en/setup), Hermes, Gemini, Copilot, OpenCode, or another ACP-compatible CLI inside WoW. The ChatGPT and Claude desktop apps don't count, because other programs can't use the CLIs bundled inside them.
5. Launch WoW Forever (or restart WoW if it was already open). Hover any item for live auction prices, or click the **TB** minimap button to open the Quick Menu.

The macOS app is signed and notarized by Apple. On Windows, the app isn't signed with a Microsoft certificate yet, so Windows SmartScreen may ask the first time you open it: choose **More info** and then **Run anyway**. All of its source code is right here in this repository.

## Questions

<details>
<summary><b>Can the addon get me banned?</b></summary>

No. The addon is built to follow Blizzard's addon policy, is 100% free and open source, and never automates gameplay or reads your screen or memory. It only uses Blizzard's standard addon API to read your character data and show live auction prices on tooltips, the same way mainstream addons like Auctionator and Raider.IO work.

</details>
<details>
<summary><b>Do I have to use the in-game AI chat?</b></summary>

No. In-game chat is completely optional and starts off. Live auction house tooltips and live character sync work out of the box for everyone, whether you use ChatGPT, Claude, another MCP app, or no AI at all. If you do turn on in-game chat, it connects to an AI CLI already signed in on your computer, like Codex, Claude Code, Hermes, Gemini, Copilot, OpenCode, or any ACP-compatible CLI.

</details>
<details>
<summary><b>What does my AI see from the game?</b></summary>

When you sign in to thott.bot, the addon syncs your character's gear, bags, bank, mail, active auctions, gold, quests, professions and lockouts to your account. If you turn on **Combat Logs**, dungeon and raid boss pulls also sync to your account (off by default; `WoW/Logs/` is strictly read-only). When using In-Game Chat, live **Game Details** (Target, Game Windows, Buffs and Debuffs, Lua Errors) all start off; **Preview** in game shows exactly what goes with each message.

</details>
<details>
<summary><b>Does the app ever act for me?</b></summary>

No. Every approval request from your AI waits in the game until you choose **Allow**, **Allow for Session** or **Deny**. If you quit the app or close WoW, your AI finishes its current task on its own, just as it would if you closed a terminal.

</details>
<details>
<summary><b>What does it cost?</b></summary>

The thott.bot app and addon are 100% free and open source. Live character sync, live auction tooltips and in-game chat require no paid subscription. In-Game Chat runs on your own AI CLI, the same as in a terminal. Connect the [thott.bot MCP](https://thott.bot/ai) to use your live character data with ChatGPT, Claude, or any MCP-compatible AI.

</details>
<details>
<summary><b>What network access does the app use?</b></summary>

The app listens on `127.0.0.1` (localhost only, protected by a random per-launch token) to show its setup and status page in your browser and receive sign-in callbacks. Outbound requests go only to `thott.bot` and `mcp.thott.bot` (for sign-in, character sync and live auction prices) and GitHub (to check for and download app updates). It never asks for Battle.net passwords or AI API keys, and never logs what you ask or what your AI answers.

</details>
<details>
<summary><b>How do I update?</b></summary>

Updates install automatically. The app downloads each new release, verifies its checksum against GitHub and installs it the next time WoW is closed. To update right away, choose **Install and Restart** in the tray or menu bar menu.

</details>
<details>
<summary><b>How do I verify a download?</b></summary>

GitHub builds each release from this source and records an attestation for each download. With the [GitHub CLI](https://cli.github.com), run `gh attestation verify thott.bot-Windows.zip --repo thott-bot/addon`, or the same command with `thott.bot-macOS.dmg`.

</details>

## Help

To report a problem, open an issue in this repository.
To report a security problem privately, email support@thott.bot.

## Build and Test

From this folder, with Go 1.26.9 or newer and Lua:

```text
go vet ./... && go test -race ./...
lua test/run.lua          # the addon, headless, against the samples
go run ./helper           # the thott.bot app
```

The app runs your local AI CLI as a child process when In-Game Chat is enabled, and serves its local browser UI strictly on `127.0.0.1`. Any addon in the game can send the same packets as `thott-bot-chat`, so your AI CLI's own permission settings decide what your AI may do.

## License

Copyright (C) 2026 Eden Blue Ventures LLC

The code is free software under the GNU General Public License, version 3 only ([LICENSE](LICENSE)).
The PT Sans fonts in the addon's `Media` folder keep their own license.
The license covers the code but not the thott.bot name or logo, so a fork must use its own name and art.

Not affiliated with Blizzard, Wowhead, ZAM or Thottbot.
