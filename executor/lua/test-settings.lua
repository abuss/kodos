-- test-settings.lua — the settings writer registry: typed config namespaces
-- (config.dconf, config.git) dispatch to handlers that emit argv actions.
-- Handlers NEVER execute: they only compute {writer, argv, tolerant, dbus}.
local settings = require("settings")

local function acts(config)
    local ok, a = pcall(settings.actions, config)
    assert(ok, "settings.actions failed: " .. tostring(a))
    return a
end

local function must_fail(config, wanted)
    local ok, err = pcall(settings.actions, config)
    assert(not ok, "expected settings failure: " .. wanted)
    assert(tostring(err):find(wanted, 1, true),
        "wrong error; wanted '" .. wanted .. "', got: " .. tostring(err))
end

local function one(config, writer)
    local a = acts(config)
    assert(#a == 1, "expected 1 action, got " .. #a)
    assert(a[1].writer == writer, "writer: " .. tostring(a[1].writer))
    return a[1]
end

-- empty config: no actions (no "settings" key downstream)
assert(#acts({}) == 0, "empty config emitted actions")

-- dconf scalars: bool/number -> literal GVariant text
local a = one({ dconf = { ["org.gnome.desktop.datetime"] = {
    automatic_timezone = true } } }, "dconf")
assert(a.argv[1] == "gsettings" and a.argv[2] == "set", "not a gsettings set argv")
assert(a.argv[3] == "org.gnome.desktop.datetime", "schema id mangled: " .. a.argv[3])
assert(a.argv[4] == "automatic-timezone" and a.argv[5] == "true",
    "bool not 'true': " .. table.concat(a.argv, " | "))

-- gsettings keys never carry underscores (gschema naming forbids them), so
-- snake_case config keys MUST reach argv hyphenated: gsettings does not
-- normalize spelling itself (odin 2026-12-07: "No such key “icon_theme”").
local hy = one({ dconf = { ["org.gnome.desktop.interface"] = {
    icon_theme = "Adwaita" } } }, "dconf")
assert(hy.argv[4] == "icon-theme",
    "underscore key passed through: " .. hy.argv[4])
assert(hy.argv[5] == "'Adwaita'", "string quoting lost: " .. hy.argv[5])
local b = one({ dconf = { s = { k = 4 } } }, "dconf")
assert(b.argv[5] == "4", "number not literal: " .. b.argv[5])
assert(a.dbus == true and a.tolerant == true, "dconf actions must be dbus+tolerant")

-- strings get GVariant single-quotes, with ' escaped
a = one({ dconf = { s = { k = "it's" } } }, "dconf")
assert(a.argv[5] == "'it\\'s'", "bad string quoting: " .. a.argv[5])

-- raw GVariant literals pass through untouched, but only whole and
-- top-level: an array element starting with < is a plain string (keybindings)
a = one({ dconf = { s = { k = "[<(uint32 2, <(1.5, -2.0)>)>]" } } }, "dconf")
assert(a.argv[5] == "[<(uint32 2, <(1.5, -2.0)>)>]", "raw literal not passed through")
a = one({ dconf = { s = { k = "@s hello" } } }, "dconf")
assert(a.argv[5] == "@s hello", "typed literal not passed through")

-- string arrays -> ['a', 'b'] (enabled_extensions, keybindings, names)
a = one({ dconf = { ["org.gnome.shell"] = {
    enabled_extensions = { "a@x", "b@y" } } } }, "dconf")
assert(a.argv[5] == "['a@x', 'b@y']", "bad array text: " .. a.argv[5])
a = one({ dconf = { s = { kb = { "<Alt>1" } } } }, "dconf")
assert(a.argv[5] == "['<Alt>1']", "keybinding array text: " .. a.argv[5])

-- empty tables have no derivable GVariant type: loud, not silent []
must_fail({ dconf = { s = { k = {} } } }, "empty")
-- nested tables (other than arrays) are not typed
must_fail({ dconf = { s = { k = { deep = { x = 1 } } } } }, "nested")

-- git: nested tables flatten to dotted keys, values as argv (no quoting)
local list = acts({ git = { user = { name = "A B", email = "a@b.c" },
    init = { defaultBranch = "main" } } })
assert(#list == 3, "expected 3 git actions, got " .. #list)
local seen = {}
for _, x in ipairs(list) do
    assert(x.writer == "git" and x.dbus == false and x.tolerant == true,
        "git action flags wrong")
    assert(x.argv[1] == "git" and x.argv[2] == "config" and x.argv[3] == "--global",
        "not a git config --global argv: " .. table.concat(x.argv, " | "))
    seen[x.argv[4] .. "=" .. x.argv[5]] = true
end
local got = {}
for k in pairs(seen) do got[#got + 1] = k end
table.sort(got)
assert(seen["user.name=A B"] and seen["user.email=a@b.c"] and seen["init.defaultBranch=main"],
    "flatten wrong: " .. table.concat(got, ", "))

-- git scalars: bool/number -> text; deep nesting flattens too
local g2 = acts({ git = { core = { autocrlf = false } } })
assert(#g2 == 1 and g2[1].argv[4] == "core.autocrlf" and g2[1].argv[5] == "false",
    "git bool not 'false': " .. table.concat(g2[1].argv, " | "))
g2 = acts({ git = { core = { pager = { max = 0 } } } })
assert(g2[1].argv[4] == "core.pager.max" and g2[1].argv[5] == "0",
    "deep git flatten wrong: " .. table.concat(g2[1].argv, " | "))

-- git has no array support YET: must fail loud, not emit argv junk
must_fail({ git = { url = { ["insteadOf"] = { "a", "b" } } } }, "array")

-- unknown namespace: typos stay loud (config itself is free-form "any")
must_fail({ nope = { x = 1 } }, "no settings writer: nope")
must_fail({ dconf = {}, nope = { x = 1 } }, "no settings writer: nope")

-- deterministic namespace order across writers: sorted (dconf before git)
list = acts({ git = { user = { name = "U" } }, dconf = { s = { k = true } } })
assert(#list == 2 and list[1].writer == "dconf" and list[2].writer == "git",
    "namespaces not sorted")
list = acts({ zsh = { zshrc = { "x" } }, ssh = { hosts = { { host = "h" } } },
    dconf = { s = { k = true } } })
assert(#list == 3 and list[1].writer == "dconf" and list[2].writer == "file"
    and list[3].writer == "file" and list[2].path == ".ssh/config",
    "namespaces not sorted across file writers")

-- rc files (#47): config.zsh.zshrc / config.bash.bashrc line lists become
-- WHOLE-FILE writes (converges idempotently; the config owns the file).
a = one({ zsh = { zshrc = { "# Zsh configuration", "export EDITOR=helix" } } }, "file")
assert(a.path == ".zshrc" and a.mode == "0644",
    "rc path/mode wrong: " .. tostring(a.path) .. "/" .. tostring(a.mode))
assert(a.content == "# Zsh configuration\nexport EDITOR=helix\n",
    "rc content wrong: " .. tostring(a.content))
assert(#acts({ zsh = { zshrc = {} } }) == 1, "empty line list must still converge")
a = one({ bash = { bashrc = { "alias ll='ls -la'" } } }, "file")
assert(a.path == ".bashrc", "bash rc path wrong: " .. tostring(a.path))

-- rc failures stay loud
must_fail({ zsh = { zshrc = { 1 } } }, "string line")
must_fail({ zsh = { other = { "x" } } }, "zshrc")
must_fail({ zsh = { zshrc = "not a list" } }, "line list")
must_fail({ zsh = {} }, "zshrc")

-- ssh (#47): host blocks in DECLARATION order (ssh is first-match-wins:
-- reordering changes behaviour), option keys sorted, 0600 (ssh refuses
-- loose-permission configs).
a = one({ ssh = { hosts = {
    { host = "*", options = { User = "u", HostName = "h" } },
    { host = "git.home", options = { User = "a", Port = 2222 } } } } }, "file")
assert(a.path == ".ssh/config" and a.mode == "0600",
    "ssh path/mode wrong: " .. tostring(a.path) .. "/" .. tostring(a.mode))
assert(a.content ==
    "Host *\n    HostName h\n    User u\n\nHost git.home\n    Port 2222\n    User a\n",
    "ssh content wrong: " .. tostring(a.content))

-- ssh failures stay loud
must_fail({ ssh = { hosts = { { options = {} } } } }, "host")
must_fail({ ssh = { hosts = { { host = "h", options = { x = { 1 } } } } } }, "scalar")
must_fail({ ssh = { extra = true } }, "hosts")

print("test-settings: ok")
