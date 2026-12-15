-- json.lua — minimal deterministic JSON codec: dict keys sorted on encode,
-- so output is byte-stable across runs (lockfiles must diff cleanly).
-- decode (added for #103 lock consumption) is the strict-ish reader of the
-- same shape: objects/arrays/strings/numbers/true/false/null; malformed
-- input returns nil (callers fail closed on that). Known simplification:
-- empty object and empty array both decode to {} (is_array tells them
-- apart on encode; nothing in-tree needs the distinction on decode).
local resolve = require("resolve")
local M = {}

local function esc(s)
    return (s:gsub('[%c\\"]', { ['\\'] = '\\\\', ['"'] = '\\"',
                               ['\n'] = '\\n', ['\t'] = '\\t', ['\r'] = '\\r' }))
end

function M.encode(v, ind)
    ind = ind or ""
    local ni = ind .. "  "
    if type(v) == "table" then
        if resolve.is_array(v) then
            if #v == 0 then return "[]" end
            local parts = {}
            for _, x in ipairs(v) do parts[#parts + 1] = ni .. M.encode(x, ni) end
            return "[\n" .. table.concat(parts, ",\n") .. "\n" .. ind .. "]"
        end
        local keys = {}
        for k in pairs(v) do keys[#keys + 1] = tostring(k) end
        table.sort(keys)
        if #keys == 0 then return "{}" end
        local parts = {}
        for _, k in ipairs(keys) do
            parts[#parts + 1] = ni .. '"' .. esc(k) .. '": ' .. M.encode(v[k], ni)
        end
        return "{\n" .. table.concat(parts, ",\n") .. "\n" .. ind .. "}"
    elseif type(v) == "string" then
        return '"' .. esc(v) .. '"'
    end
    return tostring(v)
end

-- ====== decode ======

-- BMP -> UTF-8 (no surrogates: JSON \ud800-style pairs are out of scope)
local function utf8_char(cp)
    if cp < 0x80 then return string.char(cp) end
    if cp < 0x800 then
        return string.char(0xC0 + math.floor(cp / 0x40), 0x80 + cp % 0x40)
    end
    return string.char(0xE0 + math.floor(cp / 0x1000),
                       0x80 + math.floor(cp / 0x40) % 0x40,
                       0x80 + cp % 0x40)
end

local function skip_ws(s, i)
    local _, j = s:find("^[ \t\r\n]*", i)
    return j + 1 -- find is inclusive of the empty match end; +1 past it
end

local function decode_string(s, i)
    -- s:find('"', i) must have succeeded; returns value, next index
    local out, j = {}, i + 1
    while true do
        local c = s:sub(j, j)
        if c == "" then return nil end -- unterminated
        if c == '"' then return table.concat(out), j + 1 end
        if c == "\\" then
            local e = s:sub(j + 1, j + 1)
            if e == "n" then out[#out + 1] = "\n"
            elseif e == "t" then out[#out + 1] = "\t"
            elseif e == "r" then out[#out + 1] = "\r"
            elseif e == "b" then out[#out + 1] = "\b"
            elseif e == "f" then out[#out + 1] = "\f"
            elseif e == "/" then out[#out + 1] = "/"
            elseif e == "\\" then out[#out + 1] = "\\"
            elseif e == '"' then out[#out + 1] = '"'
            elseif e == "u" then
                local hex = s:sub(j + 2, j + 5)
                if not hex:match("^%x%x%x%x$") then return nil end -- no {4} in Lua patterns
                local cp = tonumber(hex, 16)
                out[#out + 1] = utf8_char(cp)
                j = j + 4
            else return nil end
            j = j + 2
        else
            out[#out + 1] = c
            j = j + 1
        end
    end
end

local decode_value -- forward

local function decode_array(s, i)
    local arr, j = {}, skip_ws(s, i + 1)
    if s:sub(j, j) == "]" then return arr, j + 1 end
    while true do
        local v, nj = decode_value(s, j)
        if v == nil then return nil end
        arr[#arr + 1] = v
        j = skip_ws(s, nj)
        local c = s:sub(j, j)
        if c == "]" then return arr, j + 1 end
        if c ~= "," then return nil end
        j = skip_ws(s, j + 1)
    end
end

local function decode_object(s, i)
    local obj, j = {}, skip_ws(s, i + 1)
    if s:sub(j, j) == "}" then return obj, j + 1 end
    while true do
        if s:sub(j, j) ~= '"' then return nil end
        local k, nj = decode_string(s, j)
        if k == nil then return nil end
        nj = skip_ws(s, nj)
        if s:sub(nj, nj) ~= ":" then return nil end
        local v, nj2 = decode_value(s, skip_ws(s, nj + 1))
        if v == nil then return nil end
        obj[k] = v
        j = skip_ws(s, nj2)
        local c = s:sub(j, j)
        if c == "}" then return obj, j + 1 end
        if c ~= "," then return nil end
        j = skip_ws(s, j + 1)
    end
end

decode_value = function(s, i)
    local c = s:sub(i, i)
    if c == '"' then return decode_string(s, i) end
    if c == "{" then return decode_object(s, i) end
    if c == "[" then return decode_array(s, i) end
    if s:find("true", i, true) == i then return true, i + 4 end
    if s:find("false", i, true) == i then return false, i + 5 end
    if s:find("null", i, true) == i then
        -- null decodes to nil, indistinguishable from failure; callers that
        -- need null read the raw text. Nothing in-tree emits it.
        return nil, i + 4
    end
    local num = s:match("^%-?%d%.?%d*[eE]?%+?%-?%d*", i)
    if num and num ~= "" and num ~= "-" then
        local n = tonumber(num)
        if n then return n, i + #num end
    end
    return nil
end

function M.decode(text)
    if type(text) ~= "string" then return nil end
    local v, j = decode_value(text, skip_ws(text, 1))
    if v == nil then return nil end
    -- trailing garbage (except whitespace) is malformed
    if skip_ws(text, j) <= #text then return nil end
    return v
end

return M
