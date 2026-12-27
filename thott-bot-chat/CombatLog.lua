local _, T = ...

local CombatLog = {}
T.CombatLog = CombatLog

local _reloading = false

local function inTrackedInstance()
    local inInstance, instanceType = IsInInstance()
    return inInstance and (instanceType == "party" or instanceType == "raid")
end

function CombatLog.Refresh()
    if not T.settings then
        return
    end
    local logging = LoggingCombat() and true or false
    if not logging then
        T.settings._combatLogStarted = false
    end
    if thott_bot_auto_combat_log ~= true then
        if T.settings._combatLogStarted and logging then
            LoggingCombat(false)
        end
        T.settings._combatLogStarted = false
        return
    end
    if inTrackedInstance() then
        local getCVar = (C_CVar and C_CVar.GetCVar) or GetCVar
        local setCVar = (C_CVar and C_CVar.SetCVar) or SetCVar
        if getCVar and setCVar and getCVar("advancedCombatLogging") ~= "1" then
            if not (InCombatLockdown and InCombatLockdown()) then
                pcall(setCVar, "advancedCombatLogging", "1")
            end
        end
        if not logging then
            if LoggingCombat(true) then
                T.settings._combatLogStarted = true
            end
        end
    elseif T.settings._combatLogStarted then
        if logging then
            LoggingCombat(false)
        end
        T.settings._combatLogStarted = false
    end
end

function CombatLog.Init()
    if hooksecurefunc then
        if ReloadUI then
            hooksecurefunc("ReloadUI", function()
                _reloading = true
            end)
        end
        if C_UI and C_UI.Reload then
            hooksecurefunc(C_UI, "Reload", function()
                _reloading = true
            end)
        end
    end
    local frame = CreateFrame("Frame")
    frame:RegisterEvent("PLAYER_ENTERING_WORLD")
    frame:RegisterEvent("ZONE_CHANGED_NEW_AREA")
    frame:RegisterEvent("PLAYER_LOGOUT")
    frame:SetScript("OnEvent", function(_, event, isInitialLogin)
        if event == "PLAYER_LOGOUT" then
            if not _reloading and T.settings and T.settings._combatLogStarted then
                if LoggingCombat() then
                    LoggingCombat(false)
                end
                T.settings._combatLogStarted = false
            end
            _reloading = false
            return
        end
        if event == "PLAYER_ENTERING_WORLD" then
            _reloading = false
            if isInitialLogin and T.settings then
                T.settings._combatLogStarted = false
            end
        end
        CombatLog.Refresh()
    end)
end
