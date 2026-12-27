local here = arg[0]:match("^(.*)[/\\][^/\\]+$") or "."
local wow = dofile(here .. "/wow.lua")
local samples = wow.Samples(here .. "/../samples/samples.json")

local passed = 0
local function check(name, condition)
    if not condition then
        error("failed: " .. name, 2)
    end
    passed = passed + 1
end

local function find(test)
    for _, frame in ipairs(wow.frames) do
        if test(frame) then
            return frame
        end
    end
end

local function tool(name)
    return find(function(frame) return frame.glyph and frame.glyph.name == name and frame._scripts.OnClick end)
end

wow.payload = samples.payloads.offline
local T = wow.Load(here .. "/../thott-bot-chat")

-- Run 0.04 s ticks (FRAME_SECONDS in Transport.lua) until the transport sent all frames of the last packet.
local function settle()
    local last = wow.sent[#wow.sent].seq
    while T.Transport.Delivery(last) == "sending" do
        wow.Run(0.04)
    end
end
check("login loads the first slot", #wow.loaded == 1)
check("login says hello", wow.sent[1].type == "hello")
check("the helper is offline", T.Store.codex == "offline")
check("offline is not something to wait on", not T.Store.Awaiting())

local starting = CopyTable(samples.payloads.ready)
starting.rev, starting.starting, starting.threads = starting.rev - 2, true, {}
wow.payload = starting
T.Sync.Now()
check("an app still starting is waited on", T.Store.Awaiting())
local started = CopyTable(starting)
started.rev, started.starting = started.rev + 1, nil
wow.payload = started
local startLoads = #wow.loaded
wow.Run(2)
check("the next check, 2 s later, reads the started app, and with nothing awaited the checks stop", #wow.loaded == startLoads + 1 and not T.Store.Awaiting())

T.Window.Show()
check("the window opens", T.Window.IsShown())

local function fold(placed)
    local window = thott_bot_chat_window
    local top, left, height = window:GetTop(), window:GetLeft(), window:GetHeight()
    tool("minimize"):Fire("OnClick")
    check("minimize keeps the window", T.Window.IsShown())
    check("the minimized bar sits where the title bar was, wherever " .. placed, window:GetTop() == top and window:GetLeft() == left and window:GetHeight() < height)
    tool("restore"):Fire("OnClick")
    check("restore brings the window back to the same place, wherever " .. placed, window:GetTop() == top and window:GetLeft() == left and window:GetHeight() == height)
end
fold("it first opened")

wow.payload = samples.payloads.ready
T.Sync.Now()
check("the helper's threads arrive", #T.Store.Threads() == 6)
local first = T.Store.Threads()[1]
check("threads needing you come first", first.state == "needs_you" or first.state == "error")
check("two threads need you", T.Store.Waiting() == 2)

for _, thread in ipairs(T.Store.Threads()) do
    T.Window.Select(thread.id)
    check("renders " .. thread.title, T.Window.Current() == thread.id)
end

local mana = T.Store.Find("019a7c2e-0002")
T.Window.Select(mana.id)
local function header(frame)
    return frame:byte(1), frame:byte(2) * 16 + math.floor(frame:byte(3) / 16)
end
local function framesOf(tag, from)
    local count = 0
    for index = from + 1, #wow.bits do
        if wow.bits[index]:byte(1) == tag then
            count = count + 1
        end
    end
    return count
end
local framesBefore = #wow.bits
local seq = T.Actions.Reply(mana, "Thanks. Where do I train it?")
check("a reply is queued", seq ~= nil)
check("a reply is sending", T.Transport.Delivery(seq) == "sending")
check("a sent reply is awaited", T.Store.Awaiting())
check("nothing about the character is sent by default", wow.sent[#wow.sent].contextText == nil)
check("the reply shows in the transcript", T.Store.Turns(mana)[#T.Store.Turns(mana)].pending)
settle()
check("the reply's frames go out", T.Transport.Delivery(seq) == "sent")
local replyTag, blocks = header(wow.bits[#wow.bits])
check("its frames are its blocks, then repair frames for a tenth of them lost plus 8", framesOf(replyTag, framesBefore) == math.ceil(blocks / 0.9) + 8)
local framesOut = #wow.bits

wow.Run(2)
check("no ack after the window means not delivered", T.Transport.Delivery(seq) == "failed")
check("nothing more goes out unless the app asks", #wow.bits == framesOut)
local resent = T.Actions.Resend(mana, seq)
check("resend queues it again", resent ~= nil and resent ~= seq)
settle()

local tag, size = header(wow.bits[#wow.bits])
local short = CopyTable(samples.payloads.ready)
short.rev, short.short = short.rev + 50, { { tag, size, 2 } }
wow.payload = short
local beforeTopUp = #wow.bits
T.Sync.Now()
check("a payload short of the packet's blocks sends it again", T.Transport.Delivery(resent) == "sending")
settle()
check("the top-up is the 2 blocks short in repair frames, for a tenth of them lost, plus 8", framesOf(tag, beforeTopUp) == math.ceil(2 / 0.9) + 8)

local acked = CopyTable(samples.payloads.ready)
acked.rev = acked.rev + 1
acked.acks = { [T.Transport.session] = { resent } }
wow.payload = acked
T.Sync.Now()
check("the helper's ack delivers it", T.Transport.Delivery(resent) == "delivered")

local approval = T.Store.Find("019a7c2e-0004")
T.Window.Select(approval.id)
T.Actions.Answer(approval, true)
check("allow sends an approve packet", wow.sent[#wow.sent].type == "approve" and wow.sent[#wow.sent].approval == "1-12")
check("the card knows it was answered", T.Store.Answered(approval))

T.Actions.Stop(T.Store.Find("019a7c2e-0003"))
check("stop sends a stop packet", wow.sent[#wow.sent].type == "stop")

tool("plus"):Fire("OnClick")
check("new conversation has no thread", T.Window.Current() == nil)
local task = T.Actions.Ask("Plan my route from Refuge Pointe.")
check("asking starts a local task", task and task.state == "queued")
check("asking sends a create packet", wow.sent[#wow.sent].type == "create" and wow.sent[#wow.sent].model == "gpt-6.1-sol")

local adopted = CopyTable(acked)
adopted.rev = adopted.rev + 1
table.insert(adopted.threads, 1, {
    id = "019a7c2e-0006", title = "Plan my route from Refuge Pointe.", state = "active", project = "wow", cwd = "~/wow",
    model = "gpt-5.5", effort = "medium", updated = wow.now, since = wow.now, unread = false,
    origin = task.origin, turns = { { role = "user", text = "Plan my route from Refuge Pointe.", at = wow.now, context = true } },
})
wow.payload = adopted
T.Sync.Now()
check("the helper's thread replaces the local task", T.Store.Find(task.id) == nil and T.Store.Find("019a7c2e-0006") ~= nil)

local replied = CopyTable(adopted)
replied.rev = replied.rev + 1
replied.acks = { [T.Transport.session] = {} }
for _, packet in ipairs(wow.sent) do
    table.insert(replied.acks[T.Transport.session], packet.seq)
end
replied.threads[1].state = "idle"
for _, thread in ipairs(replied.threads) do
    if thread.state == "active" then
        thread.state = "idle"
    end
end
table.insert(replied.threads[1].turns, { role = "assistant", text = "Head north to **Go'Shek Farm** first.", at = wow.now })
for _, thread in ipairs(replied.threads) do
    if thread.agent == "claude" then
        thread.updated = wow.now
        table.insert(thread.turns, { role = "assistant", text = "Moved it.", at = wow.now })
    end
end
T.Window.Select("019a7c2e-0002")
local chats = #wow.chat
wow.payload = replied
T.Sync.Now()
local said = table.concat(wow.chat, "\n", chats + 1)
check("a finished reply alerts in chat, naming its agent", #wow.chat == chats + 2 and said:find("Codex replied", 1, true) and said:find("Claude replied", 1, true))
check("nothing in flight stops the checks", not T.Store.Awaiting())

local function listed(title)
    return find(function(frame) return frame.status and frame.title and frame.title._text == title and frame:IsVisible() end) ~= nil
end
check("the sidebar lists every conversation", T.settings.window.sidebar and listed("Running out of mana between pulls"))
tool("sidebar"):Fire("OnClick")
check("the sidebar closes", not T.settings.window.sidebar and not listed("Running out of mana between pulls"))
tool("sidebar"):Fire("OnClick")

local function row(title)
    return find(function(frame) return frame.status and frame.title and frame.title._text == title and frame:IsVisible() end)
end
local function text(value)
    for _, region in ipairs(wow.texts) do
        if region._text == value and region:IsVisible() then
            return region
        end
    end
end
check("each row starts with its agent", row("Running out of mana between pulls").status._text == "Codex · 4m ago")
check("Claude's rows name Claude", row("Move my mana bar after combat ends").status._text:find("^Claude · ") ~= nil)
check("rows group under their project", text("wow") ~= nil and text("ManaBar") ~= nil)
local sorter = find(function(frame) return frame.text and frame.text._text == "Projects · Recent" and frame._scripts.OnClick end)
check("the sidebar names its grouping and order", sorter ~= nil)
sorter:Fire("OnClick")
local function option(label)
    return find(function(frame) return frame.mark and frame.text and frame.text._text == label and frame._scripts.OnClick end)
end
option("None"):Fire("OnClick")
check("ungrouped rows name their project", T.settings.list.group == "none" and text("ManaBar") == nil and row("Running out of mana between pulls").status._text == "Codex · 4m ago · wow")
option("Needs You First"):Fire("OnClick")
check("the choice of grouping and order is saved", T.settings.list.sort == "needs" and sorter.text._text == "All · Needs You First")
option("By Project"):Fire("OnClick")
option("Recent"):Fire("OnClick")

T.Window.Select("019a7c2e-0002")
find(function(frame) return frame.summary and frame:IsVisible() end).summary:Fire("OnClick")
local step = find(function(frame) return frame.tool and frame.tool._text == "fetch" and frame:IsVisible() end)
check("a tool line splits the connection from the tool", step and step.text._text == "thott.bot" and step.sep:IsShown())

tool("gear"):Fire("OnClick")
local function listening()
    return find(function(frame) return frame._events and frame._events.GLOBAL_MOUSE_DOWN end)
end
local popover = listening()
wow.Event("GLOBAL_MOUSE_DOWN", "LeftButton")
check("a click outside an open popover closes it, and a closed popover stops listening for clicks", popover and not popover:IsShown() and listening() == nil)
fold("the sidebar moved it")

local function key(label)
    return find(function(frame) return frame.label and frame.label._text == label end)
end
T.Window.Select("019a7c2e-0002")
local context = find(function(frame) return frame.mark and frame.text and frame._scripts.OnClick and frame.text._text == "Game Details" end)
check("the composer shows Game Details by default when nothing is selected", context ~= nil)
local composer = find(function(frame) return frame.about end)
check("an open conversation shows its model and context left", composer.about:IsShown() and composer.about._text == "GPT-6.1-Sol · Medium · 84% ctx")
local none = true
for _, on in pairs(T.settings.context) do
    none = none and not on
end
check("nothing is sent by default", none)
context:Fire("OnClick")
local all = find(function(frame) return frame.text and frame.text._text == "Select All" and frame._scripts.OnClick end)
check("Select All is offered while nothing is sent", all ~= nil)
key("Preview"):Fire("OnClick")
check("preview explains when no options are turned on", text("No options turned on. Turn on at least one item to preview what gets sent.") ~= nil)
context:Fire("OnClick")
option("Target"):Fire("OnClick")
option("Buffs and Debuffs"):Fire("OnClick")
check("Clear All is offered while anything is sent", T.settings.context.target and all.text._text == "Clear All" and T.Context.Summary() == "Target · Buffs and Debuffs")
all:Fire("OnClick")
check("Clear All clears a partial choice in one click", not T.settings.context.target and not T.settings.context.buffs and all.text._text == "Select All")
all:Fire("OnClick")
check("Select All sends every live game detail part and compacts the footer label", T.settings.context.target and T.settings.context.window and T.settings.context.buffs and T.settings.context.errors and all.text._text == "Clear All" and T.Context.Summary() == "4 Game Details")
check("only the four live game detail toggles are offered", #T.Context.parts == 4 and option("Target") and option("Game Windows") and option("Buffs and Debuffs") and option("Lua Errors") and not option("Gear") and not option("Bags"))
key("Preview"):Fire("OnClick")
check("preview lays each part out beside its name", text("Target") ~= nil and text("Elandra |c" .. T.Kit.Hex("ink-3") .. "(npc:2601)|r level 33, hostile") ~= nil)
check("the live snapshot includes character, target, buffs and debuffs", T.Context.Text() == table.concat({
    "Game: WoW Forever 1.60.1.70170",
    "Character: Elandra (Level 33 Human Mage)",
    "Target: Elandra (npc:2601) level 33, hostile",
    "Buffs: Arcane Intellect",
    "Debuffs: Curse of Weakness",
}, "\n"))
local off = find(function(frame) return frame.label and frame.label._text == "Off" and frame._parent and frame._parent._parent == all._parent end)
context:Fire("OnClick")
off:Fire("OnClick")
check("one switch turns off everything sent besides the message", not T.settings.extras and T.Context.Text() == nil and T.Context.Summary() == "Game Details Off" and not option("Target"):IsEnabled())
T.Actions.Reply(T.Store.Find("019a7c2e-0002"), "Just this")
check("a message sent with it off asks the app to add nothing", wow.sent[#wow.sent].plain == true and wow.sent[#wow.sent].contextText == nil)
find(function(frame) return frame.label and frame.label._text == "On" and frame._parent == off._parent end):Fire("OnClick")
check("turned back on, the parts are sent again", T.settings.extras and T.Context.Text() ~= nil and option("Target"):IsEnabled())
context:Fire("OnClick")
local scale = find(function(frame) return frame.slider and frame.readout._text == "100%" end)
check("the scale slider shows the saved scale", scale ~= nil)
scale.slider:Fire("OnValueChanged", 111)
check("scale applies at once, on 5% steps", T.settings.scale == 1.1 and scale.readout._text == "110%")
local opacity = find(function(frame) return frame.slider and frame ~= scale end)
opacity.slider:Fire("OnValueChanged", 50)
check("opacity applies at once", T.settings.opacity == 0.5 and find(function(frame) return frame.fill and frame.fill._alpha == 0.5 end) ~= nil)
scale.slider:Fire("OnMouseDown")
scale.slider:Fire("OnValueChanged", 150)
check("dragging scale only updates its readout", T.settings.scale == 1.1 and scale.readout._text == "150%")
scale.slider:Fire("OnMouseUp")
check("releasing scale applies the chosen value", T.settings.scale == 1.5)
opacity.slider:Fire("OnMouseDown")
opacity.slider:Fire("OnValueChanged", 75)
check("opacity also applies during a drag", T.settings.opacity == 0.75)
opacity.slider:Fire("OnMouseUp")
local narrowComposer = T.Composer.Build(CreateFrame("Frame"), {})
narrowComposer:SetWidth(360)
narrowComposer:Set({ context = "Not sending your character", choice = "GPT-6.1-Sol · low · a very long project name", placeholder = "Ask anything" })
check("long composer labels share the available width", narrowComposer.context:GetWidth() + narrowComposer.choice:GetWidth() + 2 * T.Kit.space["space-3"] + T.Kit.space["space-2"] <= narrowComposer:GetWidth() + 0.01)
narrowComposer:Set({ context = "Level 3 Warrior · Shadowglen", about = "GPT-6.1-Sol · medium · 84% context left", placeholder = "Reply" })
narrowComposer:SetWidth(300)
narrowComposer:Fire("OnSizeChanged")
check("resizing keeps the context clear of the model information", narrowComposer.context:GetWidth() + narrowComposer.about:GetWidth() + 2 * T.Kit.space["space-3"] + T.Kit.space["space-2"] <= narrowComposer:GetWidth() + 0.01)
tool("plus"):Fire("OnClick")
local choice = find(function(frame) return frame.glyph and frame.glyph.name == "down" and frame.text and frame.text._text:find("GPT-6.1-Sol", 1, true) end)
check("new conversations show the model", choice ~= nil)
check("the picker replaces the read-only line", not composer.about:IsShown())
choice:Fire("OnClick")
local function offered(label)
    local found = option(label)
    return found ~= nil and found:IsVisible()
end
local function effortKey(label)
    return find(function(frame) return frame.label and frame.label._text == label and frame._scripts.OnClick and frame:IsVisible() end)
end
check("the picker lists only the app's models", offered("GPT-6-Astra") and not offered("Opus 5.5"))
check("efforts show in the horizontal switch", effortKey("XHigh") ~= nil and effortKey("Ultra") ~= nil)
option("GPT-6-Astra"):Fire("OnClick")
check("choosing a model is remembered", T.settings.choice.model == "gpt-6-astra")
effortKey("Ultra"):Fire("OnClick")
option("GPT-6-Astra"):Fire("OnClick")
check("choosing the model already chosen keeps its effort", T.Actions.Choice().effort == "ultra")
find(function(frame) return frame.label and frame.label._text == "Claude Code" and frame._scripts.OnClick end):Fire("OnClick")
check("switching app picks its model", T.settings.choice.model == "claude:opus" and offered("Sonnet 5.5") and not offered("GPT-6-Astra"))
local claude = T.Actions.Ask("Why does my bar move in combat?")
check("asking Claude sends a Claude create packet", wow.sent[#wow.sent].model == "claude:opus" and wow.sent[#wow.sent].effort == "high")
T.Window.Select(claude.id)
check("a new Claude conversation says where it is sending", find(function(frame) return frame.text and frame.text._text == "Sending to Claude" and frame:IsVisible() end) ~= nil)

local busy = CopyTable(samples.payloads.ready)
busy.rev = busy.rev + 50
table.insert(busy.threads, { id = "glance-new", agent = "codex", title = "A fresh reply", state = "idle", project = "wow", updated = wow.now, unread = true, turns = {} })
table.insert(busy.threads, { id = "glance-read", agent = "codex", title = "Already read", state = "idle", project = "wow", updated = wow.now, unread = false, turns = {} })
table.insert(busy.threads, { id = "6d2f9b14-0007", agent = "claude", title = claude.title, state = "active", project = claude.project, origin = claude.origin, updated = wow.now, unread = false, turns = {} })
wow.payload = busy
T.Sync.Now()
local glanced = T.Glance.Threads()
local order, rank = true, -1
for index, thread in ipairs(glanced) do
    local this = T.Store.Rank(thread)
    order = order and this >= rank and (this < 2 or T.Store.IsUnread(thread))
    if index > 1 and this == rank then
        order = order and (glanced[index - 1].updated or 0) >= (thread.updated or 0)
    end
    rank = this
end
check("the glance keeps needs you, stopped, working and replied, in that order, newest first", order and glanced[1].id == "019a7c2e-0004" and glanced[2].id == "019a7c2e-0005")
local skipped = true
for _, thread in ipairs(glanced) do
    skipped = skipped and thread.id ~= "glance-read" and thread.state ~= "history"
end
check("the glance leaves out quiet conversations", skipped and T.Store.Find("glance-new") and glanced[#glanced].state == "idle")
tool("minimize"):Fire("OnClick")
local function glance()
    local rows = {}
    for _, frame in ipairs(wow.frames) do
        if frame.word and frame.title and frame:IsVisible() then
            table.insert(rows, frame)
        end
    end
    return rows
end
local shown = glance()
check("minimized shows at most four rows", #shown == 4 and shown[1].word._text == "Needs you" and shown[2].word._text == "Stopped" and shown[3].word._text == "Working")
check("the rest are counted", text((#glanced - 4) .. " more") ~= nil)
local bar = find(function(frame) return frame.mark and frame.heading end)
check("minimized is titled with the mark and thott.bot, with only restore and close", text("thott.bot") ~= nil and bar.mark:IsShown() and not tool("gear"):IsVisible() and not tool("sidebar"):IsVisible() and tool("restore"):IsVisible() and tool("close"):IsVisible())
check("minimized is narrow", T.settings.window.mini and find(function(frame) return frame.grip end):GetWidth() == 280)
shown[2]:Fire("OnClick")
check("a glance row restores the window to it, titled without the mark", not T.settings.window.mini and T.Window.Current() == "019a7c2e-0005" and not bar.mark:IsShown())

T.Window.Select("019a7c2e-0002")
local heading = find(function(frame) return frame._scripts.OnDoubleClick end)
heading:Fire("OnDoubleClick")
local box = find(function(frame) return frame._kind == "EditBox" and frame._scripts.OnEnterPressed and frame:IsShown() and frame._text == "Running out of mana between pulls" end)
check("double-clicking the name edits it", box ~= nil)
local sentBefore = #wow.sent
box:SetText("x")
box:Fire("OnEscapePressed")
check("escape cancels a rename", #wow.sent == sentBefore and not box:IsShown())
heading:Fire("OnDoubleClick")
box:SetText("   ")
box:Fire("OnEnterPressed")
check("an empty name is ignored", #wow.sent == sentBefore)
heading:Fire("OnDoubleClick")
box:SetText("Mana between pulls")
box:Fire("OnEnterPressed")
local renamed = wow.sent[#wow.sent]
check("enter sends a rename packet", renamed.type == "rename" and renamed.thread == "019a7c2e-0002" and renamed.title == "Mana between pulls")
check("the new name shows at once", text("Mana between pulls") ~= nil and T.Store.Title(T.Store.Find("019a7c2e-0002")) == "Mana between pulls")
local confirmed = CopyTable(busy)
confirmed.rev = confirmed.rev + 1
for _, thread in ipairs(confirmed.threads) do
    if thread.id == "019a7c2e-0002" then
        thread.title = "Mana between pulls"
    end
end
wow.payload = confirmed
T.Sync.Now()
check("the helper's title takes over", T.Store.Title(T.Store.Find("019a7c2e-0002")) == "Mana between pulls")

local function tip(value)
    local region = text(value)
    for _, other in ipairs(wow.texts) do
        if other._text == value and other:IsVisible() and other._parent._parent == UIParent then
            region = other
        end
    end
    return region and region._parent._parent == UIParent and region or nil
end
local long = row("Mana between pulls")
long.title.IsTruncated = function() return true end
long:Fire("OnEnter")
check("a cut-off title shows in full on hover, in the addon's own tooltip", tip("Mana between pulls") ~= nil and GameTooltip._text == "")
long:Fire("OnLeave")
check("the tooltip goes when the pointer leaves", tip("Mana between pulls") == nil)
local whole = row("Which of my quests are close by?")
whole:Fire("OnEnter")
check("a title that fits has no tooltip", tip("Which of my quests are close by?") == nil)

T.Alerts.Tooltip(CreateFrame("Button"))
check("the minimap tooltip says thott.bot", GameTooltip._text == "thott.bot")
local toc = io.open(here .. "/../thott-bot-chat/thott-bot-chat.toc"):read("*a")
check("the AddOns list says thott.bot", toc:find("## Title: thott.bot\n", 1, true) ~= nil)

T.Fire("Problem", "low")
T.Fire("Problem", "DISABLED")
check("notices name thott.bot", text("thott.bot's update channels are turned off in the AddOns list. Turn the thott.bot group back on.") ~= nil)

context:Fire("OnClick")
all:Fire("OnClick")
check("Clear All turns every part off", not T.settings.context.target and not T.settings.context.buffs and all.text._text == "Select All")
check("with every part off nothing is attached", T.Context.Text() == nil)
check("the composer says so", T.Context.Summary() == "Game Details")

for _, part in ipairs(T.Context.parts) do
    T.settings.context[part.key] = part.key == "buffs"
end
check("buffs and debuffs go cleanly on their own", T.Context.Text() == "Game: WoW Forever 1.60.1.70170\nCharacter: Elandra (Level 33 Human Mage)\nBuffs: Arcane Intellect\nDebuffs: Curse of Weakness")
T.settings.context.buffs, T.settings.context.target = false, true
issecretvalue = function(value) return value == "Elandra" end
check("a value the game keeps secret is left out, never sent as nil", T.Context.Text() == table.concat({
    "Game: WoW Forever 1.60.1.70170",
    "Target: (npc:2601) level 33, hostile",
}, "\n"))
issecretvalue = function() return false end
T.settings.context.target = false

local function exchange(turns, n, at)
    table.insert(turns, { role = "user", text = "question " .. n, at = at })
    table.insert(turns, { role = "activity", text = "Read 1 file", items = {} })
    table.insert(turns, { role = "assistant", text = "answer " .. n, at = at + 5 })
end
local history = {}
for n = 1, 4 do
    exchange(history, n, wow.now - 100 + n * 10)
end
local function windowed(turns)
    local out = {}
    for i = math.max(1, #turns - 11), #turns do
        table.insert(out, turns[i])
    end
    return out
end
local function longThread(rev, state)
    local p = CopyTable(samples.payloads.ready)
    p.rev = p.rev + rev
    table.insert(p.threads, 1, { id = "long", agent = "codex", title = "A long conversation", state = state, project = "wow", updated = p.rev, unread = true, turns = windowed(history) })
    wow.payload = p
    T.Sync.Now()
end
longThread(200, "idle")
longThread(201, "active")
chats = #wow.chat
exchange(history, 5, wow.now)
longThread(202, "idle")
check("a reply alerts once the conversation outgrows the payload's window of turns", #wow.chat == chats + 1 and wow.chat[#wow.chat]:find("Codex replied", 1, true) ~= nil)

tool("plus"):Fire("OnClick")
local lost = T.Actions.Ask("Plan a dungeon run.")
settle()
local unseen = CopyTable(samples.payloads.ready)
unseen.rev, unseen.acks = unseen.rev + 300, { [T.Transport.session] = {} }
wow.payload = unseen
wow.Run(2)
local lostSeq = tonumber(lost.origin:match(":(%d+)$"))
check("a new conversation the app never saw reads as not delivered, no longer working, and stops being waited on", T.Transport.Delivery(lostSeq) == "failed" and not T.Store.Tracked(lostSeq) and T.Store.Rank(lost) == 2)
local again = T.Actions.Resend(lost, lostSeq)
local resentCreate = wow.sent[#wow.sent]
check("resending it sends the conversation again, not a reply", again ~= nil and resentCreate.type == "create" and resentCreate.text == "Plan a dungeon run." and lost.origin == T.Transport.session .. ":" .. again)
settle()
local adoptedAgain = CopyTable(unseen)
adoptedAgain.rev, adoptedAgain.acks = adoptedAgain.rev + 1, { [T.Transport.session] = { again } }
table.insert(adoptedAgain.threads, 1, {
    id = "019a7c2e-0007", agent = "codex", title = "Plan a dungeon run.", state = "active", project = "wow", cwd = "~/wow",
    model = "gpt-5.5", effort = "medium", updated = wow.now, since = wow.now, unread = false,
    origin = lost.origin, turns = { { role = "user", text = "Plan a dungeon run.", at = wow.now, context = true } },
})
wow.payload = adoptedAgain
T.Sync.Now()
check("the app's thread replaces the resent conversation", T.Store.Find(lost.id) == nil and T.Store.Find("019a7c2e-0007") ~= nil)

T.Window.Select("019a7c2e-0002")
local lostReply = T.Actions.Reply(T.Store.Find("019a7c2e-0002"), "And after that?")
settle()
T.Actions.Stop(T.Store.Find("019a7c2e-0003"))
local stopSeq = wow.sent[#wow.sent].seq
settle()
local later = CopyTable(adoptedAgain)
later.rev, later.acks = later.rev + 1, { [T.Transport.session] = { stopSeq } }
wow.payload = later
wow.Run(2)
check("a lost reply stays not delivered when a later packet is acked", T.Transport.Delivery(lostReply) == "failed" and T.Transport.Delivery(stopSeq) == "delivered")
local late = CopyTable(later)
late.rev, late.acks = late.rev + 1, { [T.Transport.session] = { stopSeq, lostReply } }
wow.payload = late
T.Sync.Now()
check("a late ack still delivers it", T.Transport.Delivery(lostReply) == "delivered")

local sentAt
T.On("PacketSent", function() sentAt = GetTime() end)
local loads = #wow.loaded
T.Actions.Reply(T.Store.Find("019a7c2e-0002"), "Still there?")
settle()
wow.Run(60)
local gaps, last, cadence = { 2, 3, 5, 8, 13, 13, 13 }, sentAt, #wow.loaded == loads + 7
for index = loads + 1, #wow.loaded do
    cadence = cadence and wow.loaded[index].at - last == gaps[index - loads]
    last = wow.loaded[index].at
end
check("while a conversation is working, checks follow the frames by 2 s, then come 3, 5, 8 and 13 s apart, then every 13 s", cadence)

local quiet = CopyTable(late)
quiet.rev = quiet.rev + 1
for _, thread in ipairs(quiet.threads) do
    if T.Store.Rank(thread) == 1 then
        thread.state = "idle"
    end
end
wow.payload = quiet
local unheard = T.Actions.Reply(T.Store.Find("019a7c2e-0002"), "Hello?")
settle()
wow.Run(2)
check("a message never acked stops being waited on once it reads as not delivered", T.Transport.Delivery(unheard) == "failed" and not T.Store.Tracked(unheard) and not T.Store.Awaiting())
local left = T.Transport.SlotsLeft()
loads = #wow.loaded
wow.Run(120)
check("with nothing else awaited the checks stop, spending no more of the session's 1024 loads", #wow.loaded == loads and T.Transport.SlotsLeft() == left)

-- The app's view of the saved frames with none lost: each packet's blocks by id, joined once all n are in.
local function received()
    local packets, open = {}, {}
    for _, frame in ipairs(wow.bits) do
        local tag, n, id = frame:byte(1), frame:byte(2) * 16 + math.floor(frame:byte(3) / 16), frame:byte(3) % 16 * 256 + frame:byte(4)
        local packet = open[tag]
        if not packet or packet.n ~= n then
            packet = { n = n, blocks = {}, count = 0 }
            open[tag] = packet
        end
        if id < n and not packet.blocks[id] then
            packet.blocks[id], packet.count = frame:sub(5), packet.count + 1
            if packet.count == n then
                local stream = table.concat(packet.blocks, "", 0, n - 1)
                local length = stream:byte(1) * 256 + stream:byte(2)
                table.insert(packets, { body = stream:sub(3, 2 + length), padding = stream:sub(3 + length) })
            end
        end
    end
    return packets
end
local function same(a, b)
    for key, value in pairs(a) do
        if type(value) == "table" and type(b[key]) == "table" then
            if not same(value, b[key]) then
                return false
            end
        elseif b[key] ~= value then
            return false
        end
    end
    for key in pairs(b) do
        if a[key] == nil then
            return false
        end
    end
    return true
end
local packets = received()
local intact = #packets == #wow.sent
for _, got in ipairs(packets) do
    local packet = wow.Decode(got.body)
    intact = intact and got.padding == string.rep("\0", #got.padding) and same(packet, wow.sent[packet.seq])
end
check("every packet reads back from the saved frames: a tag, its block count, ids, a 2-byte length, the JSON, zeros", intact)

-- The app's view of the client's log: each packet's lines joined, then its 2-byte length and JSON.
local function logged(from)
    local alphabet, packets, parts = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", {}, {}
    for index = from + 1, #wow.log do
        local session, packetSeq, part, count, text = wow.log[index]:match("^TBC1_(%d+)_(%d+)_(%d+)_(%d+)_([A-Z2-7]+)$")
        if session then
            local bytes, value, bits = {}, 0, 0
            for digit in text:gmatch(".") do
                value, bits = value * 32 + alphabet:find(digit, 1, true) - 1, bits + 5
                if bits >= 8 then
                    bits = bits - 8
                    table.insert(bytes, string.char(math.floor(value / 2 ^ bits)))
                    value = value % 2 ^ bits
                end
            end
            parts[tonumber(part)] = table.concat(bytes)
            if tonumber(part) == tonumber(count) then
                local stream = table.concat(parts)
                table.insert(packets, { session = "s" .. session, seq = tonumber(packetSeq), packet = wow.Decode(stream:sub(3, 2 + stream:byte(1) * 256 + stream:byte(2))) })
                parts = {}
            end
        end
    end
    return packets
end
local function pads(from)
    local bytes = 0
    for index = from + 1, #wow.log do
        if not wow.log[index]:find("^TBC1_") then
            bytes = bytes + #wow.log[index]
        end
    end
    return bytes
end
local everyPacket = logged(0)
local copied = #everyPacket == #wow.sent
for _, got in ipairs(everyPacket) do
    copied = copied and got.session == T.Transport.session and same(got.packet, wow.sent[got.seq])
end
check("every packet also goes to the client's log, and reads back from its lines", copied)

-- The app has read this UI session's packets from the client's log, and its signal files work.
local lane = { [T.Transport.session] = "log" }
local signalled = CopyTable(quiet)
signalled.rev, signalled.lanes, signalled.signal = quiet.rev + 1, lane, { ready = 3, progress = 7 }
wow.payload = signalled
T.Sync.Now()
wow.sounds.valid = true
wow.Run(10)
local longText = string.rep("Where do I find a trainer for this? ", 60)
local framesSaved, logLines, loads = #wow.bits, #wow.log, #wow.loaded
local fast = T.Actions.Reply(T.Store.Find("019a7c2e-0002"), longText)
local fastLogged = logged(logLines)
check("once the app reads the client's log, a long message goes out whole in one write, with no frames saved",
    T.Transport.Delivery(fast) == "sent" and #wow.bits == framesSaved and #fastLogged == 1 and fastLogged[1].packet.text == longText)
local longest = 0
for index = logLines + 1, #wow.log do
    longest = math.max(longest, #wow.log[index])
end
check("96 KiB of padding follows the packet, so the client writes its log to disk at once, in lines of 1000 characters at most",
    pads(logLines) >= 96 * 1024 and longest <= 1000)
local working = CopyTable(signalled)
working.rev, working.acks, working.signal = signalled.rev + 1, { [T.Transport.session] = { fast } }, { ready = 4, progress = 7 }
for _, thread in ipairs(working.threads) do
    if thread.id == "019a7c2e-0002" then
        thread.state = "active"
    end
end
wow.payload = working
wow.sounds["ready-0003"] = true
wow.Run(0.5)
check("the app's signal delivers the message within half a second", T.Transport.Delivery(fast) == "delivered" and #wow.loaded == loads + 1)
left, loads = T.Transport.SlotsLeft(), #wow.loaded
wow.Run(120)
check("while a conversation is working, nothing is loaded until the app signals a change", T.Store.Awaiting() and #wow.loaded == loads and T.Transport.SlotsLeft() == left)

local stepped = CopyTable(working)
stepped.rev, stepped.signal = working.rev + 1, { ready = 4, progress = 8 }
wow.payload = stepped
wow.sounds["progress-0007"] = true
thott_bot_chat_window:Hide()
wow.Run(30)
check("a running task's latest step is not loaded while the window is closed", #wow.loaded == loads)
T.Window.Show()
wow.Run(0.5)
check("opening the window loads the step that waited", #wow.loaded == loads + 1)

local finished = CopyTable(stepped)
finished.rev, finished.signal = stepped.rev + 1, { ready = 5, progress = 8 }
for _, thread in ipairs(finished.threads) do
    if thread.id == "019a7c2e-0002" then
        thread.state = "idle"
    end
end
wow.payload = finished
wow.sounds["ready-0004"] = true
wow.Run(0.5)
check("a finished reply shows within half a second of the app's signal", not T.Store.Awaiting() and #wow.loaded == loads + 2)

wow.muted = true
local muted = T.Actions.Reply(T.Store.Find("019a7c2e-0002"), "Is sound needed?")
local heard = CopyTable(finished)
heard.rev, heard.acks, heard.signal = finished.rev + 1, { [T.Transport.session] = { fast, muted } }, { ready = 6, progress = 8 }
for _, thread in ipairs(heard.threads) do
    if thread.id == "019a7c2e-0002" then
        thread.state = "active"
    end
end
wow.payload = heard
wow.sounds["ready-0005"] = true
loads = #wow.loaded
wow.Run(1.5)
check("with game sound off, no signal reaches the addon", #wow.loaded == loads and T.Transport.Delivery(muted) == "sent")
wow.Run(0.5)
check("with game sound off, the check 2 s after a message still delivers it", T.Transport.Delivery(muted) == "delivered" and #wow.loaded == loads + 1)
loads = #wow.loaded
wow.Run(60)
check("within 5 s the addon knows the sound is off, and checks a working conversation by the clock again", #wow.loaded >= loads + 4)
wow.muted = nil
wow.Run(5)
loads = #wow.loaded
wow.Run(60)
check("sound back on, the signals take over again and the clock checks stop", #wow.loaded == loads)
local rested = CopyTable(heard)
rested.rev, rested.signal = heard.rev + 1, { ready = 7, progress = 8 }
for _, thread in ipairs(rested.threads) do
    if thread.id == "019a7c2e-0002" then
        thread.state = "idle"
    end
end
wow.payload = rested
wow.sounds["ready-0006"] = true
wow.Run(0.5)
check("the reply that ends the wait is signalled", not T.Store.Awaiting() and #wow.loaded == loads + 1)

framesSaved, logLines = #wow.bits, #wow.log
local unread = T.Actions.Reply(T.Store.Find("019a7c2e-0002"), "Did the log reach you?")
wow.Run(2)
check("a message sent to the log alone waits out its ack window", T.Transport.Delivery(unread) == "sending" and #wow.bits == framesSaved)
wow.Run(0.04)
check("a message the app didn't read from the log goes out again in frames, still sending",
    T.Transport.Delivery(unread) == "sending" and #wow.bits > framesSaved)
settle()
local caught = CopyTable(rested)
caught.rev, caught.acks = rested.rev + 1, { [T.Transport.session] = { fast, muted, unread } }
wow.payload = caught
T.Sync.Now()
framesSaved = #wow.bits
local after = T.Actions.Reply(T.Store.Find("019a7c2e-0002"), "And this one?")
check("after that, messages go out in frames as well for the rest of the UI session",
    T.Transport.Delivery(unread) == "delivered" and T.Transport.Delivery(after) == "sending")
settle()
local both = CopyTable(caught)
both.rev, both.acks = caught.rev + 1, { [T.Transport.session] = { fast, muted, unread, after } }
wow.payload = both
T.Sync.Now()
wow.Run(2)

loads = #wow.loaded
wow.sounds["ready-0007"] = true
wow.Run(2)
check("with nothing awaited, a signal is still seen within 2 s", #wow.loaded == loads + 1)
local doubted = T.Actions.Reply(T.Store.Find("019a7c2e-0002"), "Still signalling?")
settle()
loads = #wow.loaded
wow.Run(1.9)
check("a signal that announced no new payload turns the signals off, so its file isn't loaded over and over", #wow.loaded == loads)
wow.Run(0.2)
check("with the signals off, a message is checked by the clock again", #wow.loaded == loads + 1 and T.Transport.Delivery(doubted) == "failed")

local old = CopyTable(samples.payloads.ready)
old.v, old.rev = 3, old.rev + 400
wow.payload = old
T.Sync.Now()
check("a payload from another protocol version asks to restart WoW, since the app installs its own addon", text("Restart WoW to finish setup.") ~= nil)

local link = EventRegistry.callbacks.SetItemRef
link("addon:thott-bot-chat:open:019a7c2e-0005")
check("a chat link opens its thread", T.Window.Current() == "019a7c2e-0005")

local signedOut = CopyTable(samples.payloads.ready)
signedOut.rev, signedOut.codex, signedOut.note = signedOut.rev + 99, "signed-out", "Sign in to the Codex CLI on this computer."
wow.payload = signedOut
T.Sync.Now()
check("the helper's reason shows when Codex isn't ready", find(function(frame) return frame.text and frame.text._text == signedOut.note end) ~= nil)

local away = CopyTable(samples.payloads.offline)
away.rev = signedOut.rev + 1
wow.payload = away
T.Sync.Now()
check("with the app away, the window asks for the app and the CLI it needs, and offers Try Again",
    text("Start the thott.bot App") and text("Open the thott.bot app on this computer to chat with your AI in game. Works with the Codex CLI, the Claude Code CLI and other supported CLIs.") and key("Try Again"):IsVisible())
local restart = CopyTable(samples.payloads.restart)
restart.rev = away.rev + 1
wow.payload = restart
T.Sync.Now()
check("an addon older than the app asks for a WoW restart instead of looking connected",
    text("Restart WoW Forever") and text("Quit WoW Forever completely and reopen it to finish setting up the thott.bot addon. A /reload isn't enough.") and text("Start the thott.bot App") == nil
    and not key("Try Again"):IsVisible() and not find(function(frame) return frame.about end):IsVisible())
local back = CopyTable(signedOut)
back.rev, back.codex, back.note = restart.rev + 1, "ready", ""
wow.payload = back
T.Sync.Now()

local linked = T.Format.Blocks("Train [Mage Armor](spell:6117), keep your [Hearthstone](item:6948), not [Frost Armor](spell:6117) or [Thing](item:999).", "ffffffff")[1].text
check("names the game confirms become its own links", linked:find("|Hspell:6117:0|h[Mage Armor]|h", 1, true) and linked:find("|Hitem:6948", 1, true))
check("names the game doesn't confirm stay plain text", linked:find("not Frost Armor or Thing.", 1, true) and wow.requested == 999)
wow.requested = nil
wow.Event("ITEM_DATA_LOAD_RESULT", 999, false)
T.Format.Blocks("Keep [Thing](item:999).", "ffffffff")
check("an id the game says doesn't exist is asked for once", wow.requested == nil)

local transcript = T.Transcript.Build(CreateFrame("Frame"), {})
local range = 200
function transcript:GetVerticalScrollRange() return range end
local scrolling = { id = "scroll-test", state = "idle", turns = { { role = "assistant", text = "A reply." } } }
transcript:Render(scrolling, wow.now)
wow.Run(0)
range = 260
transcript:Render(scrolling, wow.now)
wow.Run(0)
check("following replies survives a layout range change", transcript.target == range)
transcript:Fire("OnMouseWheel", 1)
local readingAt = transcript.target
range = 310
transcript:Render(scrolling, wow.now)
wow.Run(0)
check("a new reply preserves manual scrolling", transcript.target == readingAt)
transcript:ScrollToEnd()
range = 360
transcript:Render(scrolling, wow.now)
wow.Run(0)
check("returning to the bottom follows replies again", transcript.target == range)
transcript:Fire("OnMouseWheel", 1)
for _ = 1, 30 do
    wow.Run(1 / 60)
end
check("the wheel glides the transcript to where it sends it", transcript:GetVerticalScroll() == transcript.target and transcript.target < range)
range = 0
transcript:ScrollTo(0)
for _ = 1, 30 do
    wow.Run(1 / 60)
end
check("with nothing left to scroll, the transcript stops its per-frame work", transcript:GetScript("OnUpdate") == nil)

local labelled = CopyTable(samples.payloads.ready)
labelled.rev = labelled.rev + 600
for _, model in ipairs(labelled.models) do
    model.label = model.label .. " |n"
end
wow.payload = labelled
T.Sync.Now()
tool("plus"):Fire("OnClick")
check("the composer shows a model's name as the app sent it, as the picker does", choice.text._text:find(" ||n · ", 1, true) ~= nil)
local named = T.Actions.Ask(string.rep("é", 130))
check("a long question names its conversation by the first 120 characters, never half of one", named.title == string.rep("é", 120))

local function toasts(id)
    local count = 0
    for _, frame in ipairs(wow.frames) do
        if frame.stripe and frame.close and frame:IsShown() and frame.id == id then
            count = count + 1
        end
    end
    return count
end
local pulls, quests = T.Store.Find("019a7c2e-0002"), T.Store.Find("019a7c2e-0003")
T.Fire("StoreChanged", { replied = { pulls } })
T.Fire("StoreChanged", { replied = { quests } })
find(function(frame) return frame.stripe and frame.close and frame:IsShown() and frame.id == pulls.id end):Fire("OnClick")
T.Fire("StoreChanged", { replied = { quests } })
check("another reply in a conversation renews its toast instead of stacking a second", toasts(quests.id) == 1)

local cached1 = T.Format.Blocks("Use [Thunderfury](item:19019) now.", "ffffffff")
local cached2 = T.Format.Blocks("Use [Thunderfury](item:19019) now.", "ffffffff")
check("Format.Blocks caches parsed blocks for identical text", cached1 == cached2)
T.Format.Loaded("item:19019", true)
local cached3 = T.Format.Blocks("Use [Thunderfury](item:19019) now.", "ffffffff")
check("Format.Blocks invalidates its cache when an item or spell finishes loading", cached3 ~= cached1)

local editBox = find(function(frame) return frame._kind == "EditBox" and frame._scripts.OnEditFocusGained and frame._scripts.OnEditFocusLost end)
editBox:Fire("OnEditFocusLost")
if editBox:GetScript("OnUpdate") then
    editBox:Fire("OnUpdate", 1 / 60)
end
check("an unfocused composer stops its per-frame work", editBox:GetScript("OnUpdate") == nil)

local composerFrame = find(function(frame) return frame.InsertLink and frame.context end)
editBox:SetText("Is ")
editBox:Fire("OnEditFocusGained")
composerFrame:InsertLink("|cffff8000|Hitem:19019::::::::60:::::::|h[Thunderfury]|h|r")
check("shift-clicking an item link inserts it into the focused composer", editBox:GetText() == "Is [Thunderfury](item:19019)")
editBox:SetText("")
editBox:Fire("OnEditFocusLost")

local syncEntry = T.SyncState.Capture(false)
check("SyncState captures character identity, gold, bags, quests, and skills into SavedVariables", syncEntry ~= nil and thott_bot_chat_sync[syncEntry.key] == syncEntry and type(syncEntry.money) == "number" and type(syncEntry.bags) == "table" and type(syncEntry.quests) == "table")
local logBefore = #wow.log
check("SyncState.PushNow writes a TBCS1 snapshot to the client log", T.SyncState.PushNow(true) and #wow.log > logBefore and wow.log[logBefore + 1]:find("^TBCS1_") ~= nil)

ScriptErrorsFrame = { messages = { { message = "Interface\\AddOns\\Foo\\Bar.lua:12: attempt to index nil" } } }
T.settings.extras = true
T.settings.context.errors = true
local ctxWithErr = T.Context.Text()
check("Context includes recent Lua errors when enabled", ctxWithErr ~= nil and ctxWithErr:find("Recent Lua errors", 1, true) ~= nil)
T.settings.context.errors = false
ScriptErrorsFrame = nil

-- Auction prices tooltip tests
thott_bot_prices = {
    m = "us/pvp/alliance",
    t = "2026-12-09T18:00:00Z",
    p = {
        [13468] = { 450000, 480000, 510000, 14 }, -- Black Lotus
        [99901] = { 10000, 11000, 12000, 5 },     -- Vendor beats AH (sellPrice 15000)
        [99902] = { 20000, 22000, 25000, 3 },     -- Uncommon armor ilvl 55
        [11176] = { 12000, 12000, 12000, 90 },    -- Dream Dust
        [16202] = { 30000, 30000, 30000, 40 },    -- Lesser Eternal Essence
        [14343] = { 25000, 25000, 25000, 20 },    -- Small Brilliant Shard
    },
}
local origGetItemInfo = C_Item.GetItemInfo
C_Item.GetItemInfo = function(id)
    if id == 13468 then
        return "Black Lotus", "|cff1eff00|Hitem:13468|h[Black Lotus]|h|r", 2, 60, 1, "Trade Goods", "Herb", 20, "", 0, 1000, 7
    elseif id == 99901 then
        return "Cheap Plate", "|cff1eff00|Hitem:99901|h[Cheap Plate]|h|r", 2, 55, 50, "Armor", "Plate", 1, "INVTYPE_CHEST", 0, 15000, 4
    elseif id == 99902 then
        return "Green Helm", "|cff1eff00|Hitem:99902|h[Green Helm]|h|r", 2, 55, 50, "Armor", "Mail", 1, "INVTYPE_HEAD", 0, 5000, 4
    end
    return origGetItemInfo(id)
end

GameTooltip:ClearLines()
T.Prices.AddToTooltip(GameTooltip, 13468, 5)
check("Prices shows buyout with stack total and 7d Median + listed qty", #GameTooltip._lines == 2 and GameTooltip._lines[1][1] == "Auction" and GameTooltip._lines[1][2]:find("×5:", 1, true) ~= nil and GameTooltip._lines[2][1] == "7d Median" and GameTooltip._lines[2][2]:find("14 listed", 1, true) ~= nil)

T.settings.prices.history = "24h"
GameTooltip:ClearLines()
T.Prices.AddToTooltip(GameTooltip, 13468, 1)
check("Prices switches history line to 24h Median", GameTooltip._lines[2][1] == "24h Median")
T.settings.prices.history = "7d"

GameTooltip:ClearLines()
T.Prices.AddToTooltip(GameTooltip, 99901, 1)
check("Prices shows Vendor warning when vendor price beats AH after 5% cut", #GameTooltip._lines == 3 and GameTooltip._lines[3][1] == "Vendor" and GameTooltip._lines[3][2]:find("beats AH", 1, true) ~= nil)

GameTooltip:ClearLines()
T.Prices.AddToTooltip(GameTooltip, 99902, 1)
check("Prices shows Disenchant value regardless of character professions", #GameTooltip._lines == 3 and GameTooltip._lines[3][1] == "Disenchant" and GameTooltip._lines[3][2]:find("beats AH", 1, true) ~= nil)

T.settings.prices.disenchant = false
GameTooltip:ClearLines()
T.Prices.AddToTooltip(GameTooltip, 99902, 1)
check("Prices hides Disenchant line when Disenchant Value is switched off", #GameTooltip._lines == 2)
T.settings.prices.disenchant = true

T.settings.prices.enabled = false
GameTooltip:ClearLines()
T.Prices.AddToTooltip(GameTooltip, 13468, 1)
check("Prices adds nothing when Auction prices is switched off", #GameTooltip._lines == 0)
T.settings.prices.enabled = true
C_Item.GetItemInfo = origGetItemInfo

-- Quick popover opens on sync-only installs when clicking minimap or running /tb
local origExist = C_AddOns.DoesAddOnExist
C_AddOns.DoesAddOnExist = function() return false end
if T.Window.IsShown() then T.Window.Toggle() end
SlashCmdList.THOTT_BOT_CHAT("")
check("without in-game chat, /tb opens the quick popover instead of the empty chat window", not T.Window.IsShown() and text("Type /tb to reopen this menu anytime.") ~= nil and key("Sync Now") ~= nil)
C_AddOns.DoesAddOnExist = origExist

check("ACP models map to their agent name cleanly", T.Actions.Agent({ id = "acp:hermes:default" }) == "hermes" and T.Format.Agent({ agent = "hermes" }) == "Hermes" and T.Format.Agent({ agent = "opencode" }) == "OpenCode")

-- Mid-thread model/effort switching
local openThread = T.Store.Find("019a7c2e-0002")
T.Actions.ChooseForThread(openThread, "effort", "high")
T.Actions.Reply(openThread, "Think harder on this")
check("mid-thread effort switch is sent on the next reply", wow.sent[#wow.sent].type == "reply" and wow.sent[#wow.sent].effort == "high")

-- Allow always & question choice packets
local appThread = T.Store.Find("019a7c2e-0004")
appThread.approval = { id = "ap-always", kind = "command", text = "luacheck Foo.lua", reason = "" }
T.Actions.Answer(appThread, true, true)
check("Allow always sends always=true on approve packet", wow.sent[#wow.sent].type == "approve" and wow.sent[#wow.sent].always == true)

appThread.approval = { id = "ap-q", kind = "question", text = "Pick a spec", options = { "Fire", "Frost" } }
check("question approval status says waiting for your answer", T.Format.Status(appThread, wow.now) == "Waiting for your answer")
T.Actions.Answer(appThread, true, false, "Frost")
check("question approval sends the chosen option", wow.sent[#wow.sent].type == "approve" and wow.sent[#wow.sent].choice == "Frost")

-- Fenced code block grouping preserves raw text for Copy
local codeBlocks = T.Format.Blocks("Try this macro:\n```\n#showtooltip\n/cast Fireball\n```", "ffffffff")
check("fenced code groups into one copyable code block with raw text", #codeBlocks == 2 and codeBlocks[2].kind == "code" and codeBlocks[2].raw == "#showtooltip\n/cast Fireball")

-- WoW Forever two-part names (first name + surname) in Context and SyncState
local origUnitName, origUnitExists, origUnitGUID = UnitName, UnitExists, UnitGUID
UnitName = function() return "Hi", "Hat" end
UnitExists = function() return true end
UnitGUID = function() return "Player-1-00000001" end
T.settings.extras = true
T.settings.context.target = true
local ctxText = T.Context.Text() or ""
check("Context target keeps WoW Forever surname", ctxText:find("Target: Hi Hat (player)", 1, true) ~= nil)
local snap = T.SyncState.Capture(false)
check("SyncState keeps WoW Forever surname and non-empty realm", snap and snap.name == "Hi Hat" and snap.realm ~= "")
UnitName, UnitExists, UnitGUID = origUnitName, origUnitExists, origUnitGUID

-- SyncStatus distinguishes server-confirmed sync from local save
check("SyncStatus shows Saved until server ack arrives", T.Format.SyncStatus(0, wow.now) == "Saved just now")
check("SyncStatus shows Synced once server ack arrives", T.Format.SyncStatus(wow.now, wow.now) == "Synced just now")
check("SyncStatus shows Not synced yet when neither exists", T.Format.SyncStatus(0, nil) == "Not synced yet")

-- Quick menu shows companion-app note only when installed standalone without prices or desktop app
local savedReceived, savedPrices = T.Store.received, thott_bot_prices
T.Store.received = false
thott_bot_prices = nil
local standaloneMenu = T.Popovers.Menu(CreateFrame("Button"))
standaloneMenu:OpenAt(CreateFrame("Button"))
local standaloneHeight = standaloneMenu:GetHeight()
check("standalone addon install shows companion app note in Quick Menu", text("Install the free thott.bot app at thott.bot/addon for hourly auction prices and live sync.") ~= nil)
thott_bot_prices = savedPrices
standaloneMenu:Refresh()
check("Quick Menu hides companion app note once auction prices arrive", text("Install the free thott.bot app at thott.bot/addon for hourly auction prices and live sync.") == nil and standaloneMenu:GetHeight() < standaloneHeight)
T.Store.received = savedReceived
standaloneMenu:Hide()

-- Markdown web links render as plain link labels instead of raw Markdown
local linkBlocks = T.Format.Blocks("See [Item reference](https://thott.bot/items/19019) for details.", "ffffffff")
check("Markdown web links render without raw URL syntax", #linkBlocks == 1 and linkBlocks[1].text == "See Item reference for details.")

-- Model picker is visible in an existing conversation and hides when switching to new chat
T.Window.Show("019a7c2e-0002")
local pickerPanel = find(function(frame) return frame.modelLabel and frame.effortLabel and frame.project end)
local comp = find(function(frame) return frame.aboutHit and frame.choice end)
check("picker starts hidden", pickerPanel and not pickerPanel:IsVisible())
comp.aboutHit:Fire("OnClick")
check("picker is visible when opened inside an existing conversation", pickerPanel:IsShown() and pickerPanel:IsVisible())
tool("plus"):Fire("OnClick")
check("switching to new chat hides an open thread picker so it refills cleanly", not pickerPanel:IsShown() and not pickerPanel:IsVisible())

-- Cascading flyout submenus (More Models / More Projects) open and select overflow items
local clean = CopyTable(samples.payloads.ready)
clean.rev = labelled.rev + 100
wow.payload = clean
T.Sync.Now()
comp.choice:Fire("OnClick")
local moreModels = find(function(frame) return frame.arrow and frame.text and frame.text._text == "More Models" and frame:IsVisible() end)
check("picker shows More Models flyout trigger for overflow models", moreModels ~= nil)
moreModels:Fire("OnClick")
check("clicking More Models opens the flyout with overflow models", pickerPanel.flyout:IsShown() and option("Opus 5") ~= nil)
option("Opus 5"):Fire("OnClick")
check("selecting a model from More Models updates choice and closes flyout", T.settings.choice.model == "claude:claude-opus-5" and not pickerPanel.flyout:IsShown())

local moreProjects = find(function(frame) return frame.arrow and frame.text and frame.text._text == "More Projects" and frame:IsVisible() end)
check("picker shows More Projects flyout trigger when more than 3 projects exist", moreProjects ~= nil)
moreProjects:Fire("OnClick")
check("clicking More Projects opens the flyout with overflow projects", pickerPanel.flyout:IsShown() and option("WeakAuras") ~= nil)
option("WeakAuras"):Fire("OnClick")
check("selecting a project from More Projects updates project and closes flyout", T.settings.choice.cwd == "~/code/WeakAuras" and not pickerPanel.flyout:IsShown())
pickerPanel:Hide()

-- Actions.Copy sends 1-click OS clipboard packet when connected, falls back when offline
local copyBefore = #wow.sent
local fellBack = false
T.Actions.Copy("Copy this reply", function() fellBack = true end)
check("Actions.Copy sends a copy packet when connected", #wow.sent == copyBefore + 1 and wow.sent[#wow.sent].type == "copy" and wow.sent[#wow.sent].text == "Copy this reply" and not fellBack)
local savedCodex = T.Store.codex
T.Store.codex = "offline"
T.Actions.Copy("Offline reply", function() fellBack = true end)
check("Actions.Copy falls back to manual copy modal when offline", fellBack)
T.Store.codex = savedCodex

-- Minimized bar keeps full title font size so bar thickness never shifts
local barTitle = find(function(frame) return frame.mark and frame.heading end).title
local fullSize = select(2, barTitle:GetFont())
tool("minimize"):Fire("OnClick")
local miniSize = select(2, barTitle:GetFont())
check("minimized bar keeps the same title font size as the full window", fullSize == miniSize)
tool("restore"):Fire("OnClick")

-- Native WoW coin textures in AH tooltips
check("FormatMoney renders native gold/silver/copper coin icons", T.Prices.FormatMoney(12345):find("UI%-GoldIcon") ~= nil and T.Prices.FormatMoney(12345):find("UI%-SilverIcon") ~= nil and T.Prices.FormatMoney(12345):find("UI%-CopperIcon") ~= nil)
check("FormatMoney omits copper at 10g+", T.Prices.FormatMoney(123456):find("UI%-CopperIcon") == nil and T.Prices.FormatMoney(123456):find("UI%-GoldIcon") ~= nil)

-- Empty logout capture preserves prior equipped gear and bags
local prevSnap = T.SyncState.Capture(false)
thott_bot_chat_sync[prevSnap.key].equipped = { { slot = 5, id = 19019 } }
thott_bot_chat_sync[prevSnap.key].bags = { { id = 6948, count = 1 } }
local origInvLink, origInvID, origContainer = GetInventoryItemLink, GetInventoryItemID, C_Container
GetInventoryItemLink, GetInventoryItemID, C_Container = function() return nil end, function() return nil end, nil
local logoutSnap = T.SyncState.Capture(false)
GetInventoryItemLink, GetInventoryItemID, C_Container = origInvLink, origInvID, origContainer
check("empty logout capture preserves prior equipped and bags", logoutSnap and #logoutSnap.equipped == 1 and #logoutSnap.bags == 1)

-- Reagent bag (bag 5) is included in bags and never scanned into bank; bank starts at BankBag_1 (6..11)
;(function()
local savedNumTotal, savedNumReagent, savedNumBank, savedBagIndex = NUM_TOTAL_EQUIPPED_BAG_SLOTS, NUM_REAGENTBAG_SLOTS, NUM_BANKBAGSLOTS, Enum.BagIndex
NUM_TOTAL_EQUIPPED_BAG_SLOTS, NUM_REAGENTBAG_SLOTS, NUM_BANKBAGSLOTS = 5, 1, 6
Enum.BagIndex = { Bank = -1, Backpack = 0, Bag_1 = 1, Bag_2 = 2, Bag_3 = 3, Bag_4 = 4, ReagentBag = 5, BankBag_1 = 6 }
local bagContents = {
    [0] = { { itemID = 6948, stackCount = 1 } },
    [5] = { { itemID = 3860, stackCount = 20 }, { itemID = 2605, stackCount = 4 } }, -- Mithril Bar & Green Dye in Reagent Bag
    [-1] = { { itemID = 12360, stackCount = 2 } }, -- Arcanite Bar in main bank
    [6] = { { itemID = 13468, stackCount = 3 } },  -- Black Lotus in BankBag_1
    [11] = { { itemID = 17203, stackCount = 1 } }, -- Sulfuron Ingot in BankBag_6 (last bank bag)
}
local savedCContainer = C_Container
C_Container = {
    GetContainerNumSlots = function(bag) return bagContents[bag] and #bagContents[bag] or 0 end,
    GetContainerItemInfo = function(bag, slot) return bagContents[bag] and bagContents[bag][slot] or nil end,
}
local function hasItem(list, id, count)
    for _, item in ipairs(list or {}) do
        if item.id == id and (not count or item.count == count) then return true end
    end
    return false
end
local rbSnap = T.SyncState.Capture(true)
check("captureBags includes Reagent Bag (bag 5) items like Mithril Bar and Green Dye",
    hasItem(rbSnap.bags, 6948, 1) and hasItem(rbSnap.bags, 3860, 20) and hasItem(rbSnap.bags, 2605, 4))
check("captureBank excludes Reagent Bag (bag 5) and includes BankBag_1 (6) through BankBag_6 (11)",
    not hasItem(rbSnap.bank, 3860) and hasItem(rbSnap.bank, 12360, 2) and hasItem(rbSnap.bank, 13468, 3) and hasItem(rbSnap.bank, 17203, 1))

-- Modern Character Bank Tabs via C_Bank ignore Warband/Account tabs and Reagent Bag
local savedCBank, savedBankType = C_Bank, Enum.BankType
Enum.BankType = { Character = 0, Account = 2 }
C_Bank = {
    FetchPurchasedBankTabIDs = function(kind) return kind == 0 and { 6, 7 } or { 12, 13 } end,
}
bagContents[7] = { { itemID = 18562, stackCount = 5 } }
bagContents[12] = { { itemID = 99999, stackCount = 1 } }
local tabSnap = T.SyncState.Capture(true)
check("captureBank scans purchased Character Bank Tabs without Warband tabs or Reagent Bag",
    hasItem(tabSnap.bank, 13468, 3) and hasItem(tabSnap.bank, 18562, 5) and not hasItem(tabSnap.bank, 99999) and not hasItem(tabSnap.bank, 3860))
C_Bank, Enum.BankType = savedCBank, savedBankType

-- Bank bag edit right before closing the bank is captured before BANKFRAME_CLOSED pushes
wow.Event("BANKFRAME_OPENED")
bagContents[6][2] = { itemID = 12800, stackCount = 2 } -- Azerothian Diamond deposited into bank bag
wow.Event("BAG_UPDATE_DELAYED")
local logBeforeBank = #wow.log
wow.Run(25)
wow.Event("BANKFRAME_CLOSED")
check("bank bag deposit right before BANKFRAME_CLOSED is captured and pushed",
    hasItem(thott_bot_chat_sync[rbSnap.key].bank, 12800, 2) and #wow.log > logBeforeBank)

-- Mail capture preserves real stack counts and skips C.O.D. attachments
local savedInboxNum, savedInboxHeader, savedInboxLink, savedInboxItem = GetInboxNumItems, GetInboxHeaderInfo, GetInboxItemLink, GetInboxItem
GetInboxNumItems = function() return 2 end
GetInboxHeaderInfo = function(i)
    if i == 1 then return nil, nil, "Bankalt", "Mats", 5000, 0 end
    return nil, nil, "Seller", "COD", 0, 10000
end
GetInboxItemLink = function(i, slot)
    if i == 1 and slot == 1 then return "|cffffffff|Hitem:3860::::::::60:::::::|h[Mithril Bar]|h|r" end
    if i == 2 and slot == 1 then return "|cffffffff|Hitem:19019::::::::60:::::::|h[Thunderfury]|h|r" end
end
GetInboxItem = function(i, slot)
    if i == 1 and slot == 1 then return "Mithril Bar", 3860, 133217, 20, 1, true end
    if i == 2 and slot == 1 then return "Thunderfury", 19019, 135340, 1, 5, true end
end
wow.Event("MAIL_SHOW")
local mailEntry = thott_bot_chat_sync[rbSnap.key]
check("mail capture preserves stacked attachment counts and skips C.O.D. items",
    mailEntry.mail and mailEntry.mail.money == 5000 and #mailEntry.mail.items == 1 and mailEntry.mail.items[1].id == 3860 and mailEntry.mail.items[1].count == 20)
wow.Event("MAIL_CLOSED")
GetInboxNumItems, GetInboxHeaderInfo, GetInboxItemLink, GetInboxItem = savedInboxNum, savedInboxHeader, savedInboxLink, savedInboxItem

-- Auction capture converts timeLeftSeconds into 0..4 band and AUCTION_HOUSE_SHOW queries owned auctions
local savedAH = C_AuctionHouse
local ahQueried = false
C_AuctionHouse = {
    QueryOwnedAuctions = function() ahQueried = true end,
    GetNumOwnedAuctions = function() return 1 end,
    GetOwnedAuctionInfo = function() return { status = 0, itemKey = { itemID = 3860 }, quantity = 10, buyoutAmount = 50000, bidAmount = 0, timeLeftSeconds = 43200 } end,
}
wow.Event("AUCTION_HOUSE_SHOW")
wow.Run(1)
wow.Event("OWNED_AUCTIONS_UPDATED")
local aucEntry = thott_bot_chat_sync[rbSnap.key]
check("AUCTION_HOUSE_SHOW queries owned auctions and converts timeLeftSeconds to band 1..4",
    ahQueried and aucEntry.auctions and #aucEntry.auctions == 1 and aucEntry.auctions[1].timeLeft == 3)
wow.Event("AUCTION_HOUSE_CLOSED")
C_AuctionHouse = savedAH

-- Recipe capture ignores linked/guild trade skills and pushes when player's own recipes update
local savedTS = C_TradeSkillUI
local tsLinked = true
C_TradeSkillUI = {
    IsTradeSkillLinked = function() return tsLinked end,
    IsTradeSkillGuild = function() return false end,
    IsNPCCrafting = function() return false end,
    GetBaseProfessionInfo = function() return { professionName = "Blacksmithing" } end,
    GetAllRecipeIDs = function() return { 101 } end,
    GetRecipeInfo = function() return { learned = true, name = "Lionheart Helm" } end,
}
thott_bot_chat_sync[rbSnap.key].recipes = {}
wow.Event("TRADE_SKILL_SHOW")
check("recipe capture ignores another player's linked profession", thott_bot_chat_sync[rbSnap.key].recipes.Blacksmithing == nil)
tsLinked = false
wow.Run(45)
local logBeforeRec = #wow.log
wow.Event("TRADE_SKILL_DATA_SOURCE_CHANGED")
check("recipe capture records player's own recipes on TRADE_SKILL_DATA_SOURCE_CHANGED and pushes",
    thott_bot_chat_sync[rbSnap.key].recipes.Blacksmithing and thott_bot_chat_sync[rbSnap.key].recipes.Blacksmithing[1] == "Lionheart Helm" and #wow.log > logBeforeRec)
C_TradeSkillUI = savedTS

-- Bag change outside bank/mail schedules a debounced auto-sync
bagContents[5][3] = { itemID = 2840, stackCount = 15 } -- Copper Bar added to Reagent Bag
wow.Run(25)
local logBeforeBag = #wow.log
wow.Event("BAG_UPDATE_DELAYED")
check("bag change does not spam log synchronously", #wow.log == logBeforeBag)
wow.Run(35)
check("bag change auto-syncs after debounce delay", #wow.log > logBeforeBag and hasItem(thott_bot_chat_sync[rbSnap.key].bags, 2840, 15))

-- Prices.AddToTooltip does not apply hovered bag stack count to non-GameTooltip compare/link tooltips
local savedFoci = GetMouseFoci
GetMouseFoci = function() return { { count = 20 } } end
local linkTip = CreateFrame("GameTooltip", "ItemRefTooltip", UIParent)
linkTip._lines = {}
function linkTip:AddDoubleLine(left, right) table.insert(self._lines, { left, right }) end
function linkTip:ClearLines() self._lines = {} self._tbPriceShown = nil end
T.Prices.AddToTooltip(linkTip, 13468)
check("Prices does not multiply ItemRefTooltip by hovered bag stack count", #linkTip._lines == 2 and linkTip._lines[1][2]:find("×20:", 1, true) == nil)
GetMouseFoci = savedFoci

C_Container = savedCContainer
NUM_TOTAL_EQUIPPED_BAG_SLOTS, NUM_REAGENTBAG_SLOTS, NUM_BANKBAGSLOTS, Enum.BagIndex = savedNumTotal, savedNumReagent, savedNumBank, savedBagIndex
end)()

-- CombatLog auto-recording, ownership, C_CVar, and logout vs reload behavior
;(function()
    local savedAuto = thott_bot_auto_combat_log
    local savedCCVar, savedGetCVar, savedSetCVar = C_CVar, GetCVar, SetCVar

    -- Off by default: entering a raid does not start logging.
    thott_bot_auto_combat_log = false
    wow.inInstance, wow.instanceType, wow.loggingCombat = true, "raid", false
    wow.cvars.advancedCombatLogging = "0"
    wow.Event("PLAYER_ENTERING_WORLD", true)
    check("combat log stays off in a raid when auto-recording is disabled", not wow.loggingCombat and not T.settings._combatLogStarted)

    -- Enabled: entering a dungeon turns on advancedCombatLogging via C_CVar and starts logging.
    thott_bot_auto_combat_log = true
    wow.inInstance, wow.instanceType = true, "party"
    wow.Event("ZONE_CHANGED_NEW_AREA")
    check("entering a dungeon with auto-recording on enables advancedCombatLogging via C_CVar and starts logging",
        wow.loggingCombat and T.settings._combatLogStarted and wow.cvars.advancedCombatLogging == "1")

    -- Leaving to open world stops addon-started logging.
    wow.inInstance, wow.instanceType = false, "none"
    wow.Event("ZONE_CHANGED_NEW_AREA")
    check("leaving a dungeon stops addon-started combat logging", not wow.loggingCombat and not T.settings._combatLogStarted)

    -- Non-PvE instance (battleground) does not start logging.
    wow.inInstance, wow.instanceType = true, "pvp"
    wow.Event("ZONE_CHANGED_NEW_AREA")
    check("entering a battleground does not start combat logging", not wow.loggingCombat and not T.settings._combatLogStarted)

    -- Manual /combatlog is never stopped when leaving an instance or logging out.
    wow.loggingCombat = true
    wow.inInstance, wow.instanceType = true, "raid"
    wow.Event("ZONE_CHANGED_NEW_AREA")
    check("manual combat logging is not claimed by the addon", wow.loggingCombat and not T.settings._combatLogStarted)
    wow.inInstance, wow.instanceType = false, "none"
    wow.Event("ZONE_CHANGED_NEW_AREA")
    check("leaving a raid does not stop manual combat logging", wow.loggingCombat)
    wow.Event("PLAYER_LOGOUT")
    check("logging out does not stop manual combat logging", wow.loggingCombat)
    wow.loggingCombat = false

    -- Logging out to character select from an instance stops addon-started logging so alts in open world do not leak.
    wow.inInstance, wow.instanceType = true, "raid"
    wow.Event("ZONE_CHANGED_NEW_AREA")
    check("entering a raid starts addon-owned logging", wow.loggingCombat and T.settings._combatLogStarted)
    wow.Event("PLAYER_LOGOUT")
    check("logging out without reloading stops addon-started combat logging", not wow.loggingCombat and not T.settings._combatLogStarted)

    -- ReloadUI keeps logging active across reload; C_UI.Reload does the same.
    wow.inInstance, wow.instanceType = true, "raid"
    wow.Event("ZONE_CHANGED_NEW_AREA")
    ReloadUI()
    wow.Event("PLAYER_LOGOUT")
    check("ReloadUI preserves addon-started combat logging across PLAYER_LOGOUT", wow.loggingCombat and T.settings._combatLogStarted)
    wow.Event("PLAYER_ENTERING_WORLD", false)
    C_UI.Reload()
    wow.Event("PLAYER_LOGOUT")
    check("C_UI.Reload preserves addon-started combat logging across PLAYER_LOGOUT", wow.loggingCombat and T.settings._combatLogStarted)

    -- Disabling auto-recording and reloading stops logging on PLAYER_ENTERING_WORLD.
    thott_bot_auto_combat_log = false
    wow.Event("PLAYER_ENTERING_WORLD", false)
    check("reloading after turning auto-recording off stops addon-started logging", not wow.loggingCombat and not T.settings._combatLogStarted)

    -- Fallback to global GetCVar/SetCVar when C_CVar is absent.
    local legacyCVar = "0"
    C_CVar = nil
    GetCVar = function(name) return name == "advancedCombatLogging" and legacyCVar or nil end
    SetCVar = function(name, val) if name == "advancedCombatLogging" then legacyCVar = tostring(val) end end
    thott_bot_auto_combat_log = true
    wow.inInstance, wow.instanceType = true, "party"
    wow.Event("ZONE_CHANGED_NEW_AREA")
    check("falls back to global GetCVar and SetCVar when C_CVar is unavailable", legacyCVar == "1" and wow.loggingCombat)

    -- Clean up test state.
    wow.inInstance, wow.instanceType = false, "none"
    wow.Event("ZONE_CHANGED_NEW_AREA")
    C_CVar, GetCVar, SetCVar = savedCCVar, savedGetCVar, savedSetCVar
    thott_bot_auto_combat_log = savedAuto
end)()

print(string.format("ok %d checks", passed))
