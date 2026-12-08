-- settings.lua — registry mapping environment.config namespaces to settings
-- writers. A handler turns the typed config subtree into ACTIONS:
-- {writer, argv, tolerant, dbus}. Handlers NEVER execute: the Go executor
-- runs the argv vectors after farm activation (git/gsettings may come from
-- the freshly activated profile), and the plan stays inspectable. Adding a
-- tool = register a handler here; config keeps declaring data, never commands.
--
-- HOW TO REGISTER A WRITER (example: ssh config):
--   1. handler(config_subtree) -> action list. One argv vector per setting,
--      argv NOT a shell string (quoting stays the tool's problem); emit
--      deterministic order (sort keys). error(msg, 0) for unrepresentable
--      values — the message already carries the config.* path.
--   2. Flags: tolerant = missing tool/schema is a printed SKIP, not a failed
--      apply (true for anything a headless box lacks); dbus = needs a
--      session bus (wrapped in dbus-run-session when applying without one).
--   3. Register + test: M.register("ssh", ssh_handler), then extend
--      test-settings.lua (typing, failures, order) — the suite is the
--      contract. Config authors get the namespace for free: unknown
--      namespaces are already rejected at userconf dispatch.
local resolve = require("resolve")
local is_array = resolve.is_array
local M = {}

-- GVariant text for dconf values. A complete raw GVariant literal (the
-- weather-style monsters: '[<...>]', '[(...)]', '@type x') passes through
-- untouched, but ONLY as a whole top-level value: array elements are always
-- quoted, else keybindings like '<Alt>1' would masquerade as literals.
local function is_raw_literal(v)
    if v:sub(1, 1) == "@" then return true end
    local second = v:sub(2, 2)
    return v:sub(1, 1) == "[" and (second == "<" or second == "(" or second == "[")
end

local function gvariant(v, where, nested)
    local t = type(v)
    if t == "boolean" or t == "number" then return tostring(v) end
    if t == "string" then
        if not nested and is_raw_literal(v) then return v end
        return "'" .. v:gsub("'", "\\'") .. "'"
    end
    if t == "table" then
        if next(v) == nil then
            error(where .. ": empty table has no derivable GVariant type", 0)
        end
        if not is_array(v) then
            error(where .. ": nested tables not supported (use a raw GVariant string)", 0)
        end
        local parts = {}
        for i, e in ipairs(v) do
            if type(e) == "table" then
                error(where .. ": nested tables not supported in arrays", 0)
            end
            parts[i] = gvariant(e, where, true)
        end
        return "[" .. table.concat(parts, ", ") .. "]"
    end
    error(where .. ": unsupported value type " .. t, 0)
end

-- gsettings keys are lowercase-and-dashes by definition (gschema naming
-- forbids underscores), so snake_case config keys are normalized here: the
-- gsettings CLI does NOT accept underscore spelling (odin 2026-12-07:
-- 33 of 35 settings SKIPped as "No such key “icon_theme”").
local function dconf_handler(cfg)
    local actions = {}
    local schemas = {}
    for schema in pairs(cfg) do schemas[#schemas + 1] = schema end
    table.sort(schemas)
    for _, schema in ipairs(schemas) do
        local keys = {}
        for k in pairs(cfg[schema] or {}) do keys[#keys + 1] = k end
        table.sort(keys)
        for _, key in ipairs(keys) do
            local text = gvariant(cfg[schema][key], "config.dconf." .. schema .. "." .. key)
            actions[#actions + 1] = {
                writer = "dconf",
                argv = { "gsettings", "set", schema, key:gsub("_", "-"), text },
                tolerant = true,   -- missing schema (headless, extension-gone) = SKIP
                dbus = true,       -- dconf needs a session bus
            }
        end
    end
    return actions
end

-- git config: nested tables flatten to dotted keys; argv carries values
-- directly (exec, not shell) so quoting is git's problem, not ours.
-- Arrays/subsections unsupported YET: git multi-values need --add semantics.
local function git_handler(cfg)
    local actions = {}
    local function walk(prefix, t)
        local keys = {}
        for k in pairs(t) do keys[#keys + 1] = k end
        table.sort(keys)
        for _, k in ipairs(keys) do
            local v, where = t[k], "config.git." .. prefix .. k
            if type(v) == "table" then
                if next(v) == nil then
                    error(where .. ": empty table has no git config meaning", 0)
                end
                if is_array(v) then
                    error(where .. ": git array values not supported yet", 0)
                end
                walk(prefix .. k .. ".", v)
            elseif type(v) == "function" then
                error(where .. ": unsupported value type function", 0)
            else
                actions[#actions + 1] = {
                    writer = "git",
                    argv = { "git", "config", "--global", prefix .. k, tostring(v) },
                    tolerant = true,   -- git not installed on this box = SKIP
                    dbus = false,
                }
            end
        end
    end
    walk("", cfg)
    return actions
end

-- registration is the extension point: one entry per config.* namespace.
local registry = {}
function M.register(namespace, handler) registry[namespace] = handler end
M.register("dconf", dconf_handler)
M.register("git", git_handler)

-- actions(config_table) -> ordered action list, namespaces sorted for a
-- deterministic plan. Unknown namespace = loud (config itself is free-form
-- "any", so this is where typos surface).
function M.actions(config)
    local namespaces = {}
    for ns in pairs(config or {}) do namespaces[#namespaces + 1] = ns end
    table.sort(namespaces)
    local actions = {}
    for _, ns in ipairs(namespaces) do
        local handler = registry[ns]
        if not handler then
            local known = {}
            for k in pairs(registry) do known[#known + 1] = k end
            table.sort(known)
            error("no settings writer: " .. ns
                .. " (registered: " .. table.concat(known, ", ") .. ")", 0)
        end
        for _, a in ipairs(handler(config[ns])) do actions[#actions + 1] = a end
    end
    return actions
end

return M
