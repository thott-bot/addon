local _, T = ...

local Prices = {}
T.Prices = Prices

-- Classic / Forever enchanting material IDs for expected Disenchant value.
local MATS = {
    STRANGE_DUST = 10940, SOUL_DUST = 11083, VISION_DUST = 11137, DREAM_DUST = 11176, ILLUSION_DUST = 16204,
    LESSER_MAGIC = 10938, GREATER_MAGIC = 10939, LESSER_ASTRAL = 10998, GREATER_ASTRAL = 11082,
    LESSER_MYSTIC = 11134, GREATER_MYSTIC = 11135, LESSER_NETHER = 11174, GREATER_NETHER = 11175,
    LESSER_ETERNAL = 16202, GREATER_ETERNAL = 16203,
    SMALL_GLIMMERING = 10978, LARGE_GLIMMERING = 11084, SMALL_GLOWING = 11138, LARGE_GLOWING = 11139,
    SMALL_RADIANT = 11177, LARGE_RADIANT = 11178, SMALL_BRILLIANT = 14343, LARGE_BRILLIANT = 14344,
    NEXUS_CRYSTAL = 20725,
}

-- Expected material yields by max item level for Uncommon (2) items:
-- { maxIlvl, dustID, dustAvg, essenceID, essenceAvg, shardID, shardChance }
local UNCOMMON_BRACKETS = {
    { 15, MATS.STRANGE_DUST, 1.5, MATS.LESSER_MAGIC, 1.5, nil, 0 },
    { 20, MATS.STRANGE_DUST, 2.5, MATS.GREATER_MAGIC, 1.5, MATS.SMALL_GLIMMERING, 0.05 },
    { 25, MATS.STRANGE_DUST, 5.0, MATS.LESSER_ASTRAL, 1.5, MATS.SMALL_GLIMMERING, 0.05 },
    { 30, MATS.SOUL_DUST, 1.5, MATS.GREATER_ASTRAL, 1.5, MATS.LARGE_GLIMMERING, 0.05 },
    { 35, MATS.SOUL_DUST, 3.5, MATS.LESSER_MYSTIC, 1.5, MATS.SMALL_GLOWING, 0.05 },
    { 40, MATS.VISION_DUST, 1.5, MATS.GREATER_MYSTIC, 1.5, MATS.LARGE_GLOWING, 0.05 },
    { 45, MATS.VISION_DUST, 3.5, MATS.LESSER_NETHER, 1.5, MATS.SMALL_RADIANT, 0.05 },
    { 50, MATS.DREAM_DUST, 1.5, MATS.GREATER_NETHER, 1.5, MATS.LARGE_RADIANT, 0.05 },
    { 55, MATS.DREAM_DUST, 3.5, MATS.LESSER_ETERNAL, 1.5, MATS.SMALL_BRILLIANT, 0.05 },
    { 60, MATS.ILLUSION_DUST, 1.5, MATS.GREATER_ETERNAL, 1.5, MATS.LARGE_BRILLIANT, 0.05 },
    { 92, MATS.ILLUSION_DUST, 3.5, MATS.GREATER_ETERNAL, 2.5, MATS.LARGE_BRILLIANT, 0.05 },
}

-- Rare (3) items yield 1 shard (100%).
local RARE_SHARDS = {
    { 25, MATS.SMALL_GLIMMERING },
    { 30, MATS.LARGE_GLIMMERING },
    { 35, MATS.SMALL_GLOWING },
    { 40, MATS.LARGE_GLOWING },
    { 45, MATS.SMALL_RADIANT },
    { 50, MATS.LARGE_RADIANT },
    { 55, MATS.SMALL_BRILLIANT },
    { 92, MATS.LARGE_BRILLIANT },
}

local NON_DE_SLOTS = {
    INVTYPE_BODY = true,
    INVTYPE_TABARD = true,
    INVTYPE_BAG = true,
    INVTYPE_QUIVER = true,
    INVTYPE_AMMO = true,
    INVTYPE_THROWN = true,
}

local GOLD_ICON = "|TInterface\\MoneyFrame\\UI-GoldIcon:12:12:2:0|t"
local SILVER_ICON = "|TInterface\\MoneyFrame\\UI-SilverIcon:12:12:2:0|t"
local COPPER_ICON = "|TInterface\\MoneyFrame\\UI-CopperIcon:12:12:2:0|t"

function Prices.FormatMoney(copper)
    copper = math.floor((copper or 0) + 0.5)
    if copper <= 0 then
        return "0" .. COPPER_ICON
    end
    local g = math.floor(copper / 10000)
    local s = math.floor(copper / 100) % 100
    local c = copper % 100
    if g >= 10 then
        if s > 0 then
            return string.format("%d%s %d%s", g, GOLD_ICON, s, SILVER_ICON)
        end
        return string.format("%d%s", g, GOLD_ICON)
    elseif g > 0 then
        if c > 0 then
            return string.format("%d%s %d%s %d%s", g, GOLD_ICON, s, SILVER_ICON, c, COPPER_ICON)
        elseif s > 0 then
            return string.format("%d%s %d%s", g, GOLD_ICON, s, SILVER_ICON)
        end
        return string.format("%d%s", g, GOLD_ICON)
    elseif s > 0 then
        if c > 0 then
            return string.format("%d%s %d%s", s, SILVER_ICON, c, COPPER_ICON)
        end
        return string.format("%d%s", s, SILVER_ICON)
    end
    return string.format("%d%s", c, COPPER_ICON)
end

local function itemPrice(id)
    local data = thott_bot_prices and thott_bot_prices.p
    local row = data and data[id]
    return row and row[1] or 0
end

function Prices.DisenchantValue(quality, ilvl, classID, equipLoc)
    if not quality or not ilvl or ilvl < 5 or ilvl > 92 then
        return 0
    end
    if classID ~= 2 and classID ~= 4 then
        return 0
    end
    if equipLoc and NON_DE_SLOTS[equipLoc] then
        return 0
    end
    if quality == 2 then
        for _, b in ipairs(UNCOMMON_BRACKETS) do
            if ilvl <= b[1] then
                local dustVal = itemPrice(b[2]) * b[3]
                local essVal = itemPrice(b[4]) * b[5]
                local shardVal = b[6] and itemPrice(b[6]) or 0
                local shardP = b[7]
                -- Weapons heavily favor essence (75%), armor heavily favors dust (75%).
                local dustP = classID == 2 and (0.20) or (0.75)
                local essP = classID == 2 and (0.75) or (0.20)
                if shardP == 0 then
                    dustP = classID == 2 and 0.25 or 0.75
                    essP = 1 - dustP
                end
                local ev = dustVal * dustP + essVal * essP + shardVal * shardP
                return math.floor(ev + 0.5)
            end
        end
    elseif quality == 3 then
        for _, b in ipairs(RARE_SHARDS) do
            if ilvl <= b[1] then
                return itemPrice(b[2])
            end
        end
    elseif quality == 4 and ilvl >= 55 then
        local nexus = itemPrice(MATS.NEXUS_CRYSTAL)
        if nexus > 0 then
            return nexus
        end
        return itemPrice(MATS.LARGE_BRILLIANT) * 2
    end
    return 0
end

local function hoveredStackCount()
    local foci = GetMouseFoci and GetMouseFoci()
    local focus = foci and foci[1] or (GetMouseFocus and GetMouseFocus())
    if not focus then
        return 1
    end
    if type(focus.count) == "number" and focus.count > 1 then
        return focus.count
    end
    if C_Container and C_Container.GetContainerItemInfo then
        local bag, slot
        if focus.GetBankTabID and focus.GetContainerSlotID then
            local ok, b = pcall(focus.GetBankTabID, focus)
            local ok2, s = pcall(focus.GetContainerSlotID, focus)
            if ok and ok2 then
                bag, slot = b, s
            end
        elseif focus.GetBagID and focus.GetID then
            local ok, b = pcall(focus.GetBagID, focus)
            local ok2, s = pcall(focus.GetID, focus)
            if ok and ok2 then
                bag, slot = b, s
            end
        elseif focus.GetID and focus.GetParent then
            local ok, s = pcall(focus.GetID, focus)
            local okP, parent = pcall(focus.GetParent, focus)
            if ok and okP and parent and parent.GetID then
                local okB, b = pcall(parent.GetID, parent)
                if okB then
                    bag, slot = b, s
                end
            end
        end
        if type(bag) == "number" and type(slot) == "number" then
            local info = C_Container.GetContainerItemInfo(bag, slot)
            if info and info.stackCount and info.stackCount > 1 then
                return info.stackCount
            end
        end
    end
    return 1
end

local function lookupItemInfo(id)
    local fn = (C_Item and C_Item.GetItemInfo) or GetItemInfo
    if not fn then
        return nil
    end
    local _, _, quality, ilvl, _, _, _, _, equipLoc, _, sellPrice, classID = fn(id)
    return quality, ilvl, equipLoc, sellPrice or 0, classID
end

function Prices.AddToTooltip(tooltip, itemID, stackCount)
    local cfg = T.settings and T.settings.prices
    if not cfg or not cfg.enabled or not itemID then
        return
    end
    local data = thott_bot_prices and thott_bot_prices.p
    if not data then
        return
    end
    if tooltip._tbPriceShown then
        return
    end
    if not tooltip._tbHooked and tooltip.HookScript then
        tooltip._tbHooked = true
        local function clear(t)
            t._tbPriceShown = nil
        end
        tooltip:HookScript("OnTooltipCleared", clear)
        tooltip:HookScript("OnHide", clear)
    end
    local row = data[itemID]
    local quality, ilvl, equipLoc, sellPrice, classID = lookupItemInfo(itemID)
    local buyout = row and row[1] or 0
    local m24 = row and row[2] or 0
    local m7 = row and row[3] or 0
    local qty = row and row[4] or 0
    local count = stackCount or (tooltip == GameTooltip and hoveredStackCount() or 1)
    if count < 1 then
        count = 1
    end

    local added = false
    local function addLine(left, right, lr, lg, lb, rr, rg, rb)
        tooltip:AddDoubleLine(left, right, lr or 0.74, lg or 0.74, lb or 0.78, rr or 0.96, rg or 0.96, rb or 0.96)
        added = true
    end

    if buyout > 0 and cfg.buyout then
        local right = Prices.FormatMoney(buyout)
        if cfg.stack and count > 1 then
            right = right .. " |cffb0b0ba(×" .. count .. ":|r " .. Prices.FormatMoney(buyout * count) .. "|cffb0b0ba)|r"
        end
        addLine("Auction", right, 0.89, 0.80, 0.58, 1, 1, 1)
    end

    local histMode = cfg.history or "7d"
    local histVal = histMode == "24h" and m24 or (histMode == "7d" and m7 or 0)
    if histVal > 0 or (cfg.qty and qty > 0) then
        if histVal > 0 then
            local left = histMode == "24h" and "24h Median" or "7d Median"
            local right = Prices.FormatMoney(histVal)
            if cfg.qty and qty > 0 then
                right = right .. " |cffb0b0ba· " .. qty .. " listed|r"
            end
            addLine(left, right, 0.70, 0.70, 0.74, 0.88, 0.88, 0.92)
        elseif cfg.qty and qty > 0 then
            addLine("Listed", tostring(qty), 0.70, 0.70, 0.74, 0.88, 0.88, 0.92)
        end
    end

    local ahNet = buyout > 0 and math.floor(buyout * 0.95) or 0
    if cfg.vendor and sellPrice > 0 and buyout > 0 and sellPrice > ahNet then
        addLine("Vendor", Prices.FormatMoney(sellPrice) .. " |cffe8bc70(beats AH)|r", 0.70, 0.70, 0.74, 0.96, 0.96, 0.96)
    elseif cfg.disenchant then
        local deVal = Prices.DisenchantValue(quality, ilvl, classID, equipLoc)
        if deVal > 0 then
            local suffix = (ahNet > 0 and deVal > ahNet) and " |cffe8bc70(beats AH)|r" or ""
            addLine("Disenchant", "~" .. Prices.FormatMoney(deVal) .. suffix, 0.70, 0.70, 0.74, 0.88, 0.88, 0.96)
        end
    end

    if added then
        tooltip._tbPriceShown = true
    end
end

function Prices.Init()
    if TooltipDataProcessor and TooltipDataProcessor.AddTooltipPostCall and Enum and Enum.TooltipDataType and Enum.TooltipDataType.Item then
        TooltipDataProcessor.AddTooltipPostCall(Enum.TooltipDataType.Item, function(tooltip, data)
            if not tooltip or not data or not data.id then
                return
            end
            if issecretvalue and issecretvalue(data.id) then
                return
            end
            local count = data.stackCount
            if issecretvalue and issecretvalue(count) then
                count = nil
            end
            Prices.AddToTooltip(tooltip, data.id, type(count) == "number" and count > 0 and count or nil)
        end)
    else
        local function onSetItem(tooltip)
            local _, link = tooltip:GetItem()
            local id = type(link) == "string" and tonumber(link:match("item:(%d+)"))
            if id then
                Prices.AddToTooltip(tooltip, id)
            end
        end
        for _, tip in ipairs({ GameTooltip, ItemRefTooltip, ShoppingTooltip1, ShoppingTooltip2 }) do
            if tip and tip.HookScript then
                tip:HookScript("OnTooltipSetItem", onSetItem)
            end
        end
    end
end
