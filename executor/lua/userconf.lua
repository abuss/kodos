-- userconf.lua — merge a system-seeded user environment with a user config.
-- Arguments: system config, optional user config, username, JSON system repo names.
local validate = require("validate")
local json = require("json")
local b64 = require("b64")
local settings = require("settings")

local system_path = assert(arg[1], "system config path required")
local user_path = arg[2] or ""
local username = assert(arg[3], "username required")
local system_repo_names_json = assert(arg[4], "system repo names JSON required")

local function file_exists(path)
    if path == "" then return false end
    local f = io.open(path)
    if not f then return false end
    f:close()
    return true
end

local system = dofile(system_path) or {}
local seed = ((system.users or {})[username] or {}).environment or {}
local user = nil
if file_exists(user_path) then user = dofile(user_path) or {} end

if not user and next(seed) == nil then
    io.stderr:write("USER ERROR: no user config (" .. user_path
        .. ") and no users." .. username .. ".environment seed\n")
    os.exit(1)
end
user = user or {}

-- The seed is the SYSTEM config's users.<name>.environment: a superset
-- shape (services/dotfiles there are the system home layer, consumed
-- by system apply, never by us — we read packages/files/repos/config). Its
-- aur/flatpak entries flow like any other (#48): AUR names are built into
-- the user store at apply, flatpak ids install into the user's flatpak
-- instance. Packages merge ADDITIVELY (seed first, user appended), like
-- system layers: seed packages are already installed system-wide, so
-- mirroring them into the user profile costs a store entry, never loses a
-- binary. On a name collision the USER entry wins (its pin/repo choice
-- overrides the seed's).
local merged = { packages = {} }
local byName = {}
local function add(pkg)
    merged.packages[#merged.packages + 1] = pkg
    if type(pkg) == "table" then byName[pkg.name] = #merged.packages end
end
for _, p in ipairs(seed.packages or {}) do
    add(p)
end
for _, p in ipairs(user.packages or {}) do
    if type(p) == "table" and byName[p.name] then
        merged.packages[byName[p.name]] = p
    else
        add(p)
    end
end

merged.files = {}
for k, v in pairs(seed.files or {}) do merged.files[k] = v end
for k, v in pairs(user.files or {}) do merged.files[k] = v end

-- fetch: repos downloaded to ~/.kodos/fetch before file staging (the Go
-- side resolves the map after this script runs); files reference them via
-- the fetch: prefix. Merged per name like files: the user's entry wholly
-- replaces the seed's.
merged.fetch = {}
for k, v in pairs(seed.fetch or {}) do merged.fetch[k] = v end
for k, v in pairs(user.fetch or {}) do merged.fetch[k] = v end

-- config: namespace-keyed settings source (dconf, git, ...). Namespaces
-- merge per KEY like files: the user's namespace subtree wholly replaces the
-- seed's. Consumed here via the settings registry (services/dotfiles stay
-- inert system-home-layer keys).
merged.config = {}
for k, v in pairs(seed.config or {}) do merged.config[k] = v end
for k, v in pairs(user.config or {}) do merged.config[k] = v end

local system_repos = {}
local pos = 1
local function skip_space()
    pos = system_repo_names_json:match("^%s*()", pos) or pos
end
skip_space()
if system_repo_names_json:sub(pos, pos) ~= "[" then
    io.stderr:write("USER ERROR: invalid system repo names JSON\n")
    os.exit(1)
end
pos = pos + 1
skip_space()
while system_repo_names_json:sub(pos, pos) ~= "]" do
    local _, finish, name = system_repo_names_json:find('^"([^"\\]+)"', pos)
    if not name then
        io.stderr:write("USER ERROR: invalid system repo names JSON\n")
        os.exit(1)
    end
    system_repos[name] = true
    pos = finish + 1
    skip_space()
    local comma = system_repo_names_json:sub(pos, pos)
    if comma == "," then
        pos = pos + 1
        skip_space()
    elseif comma ~= "]" then
        io.stderr:write("USER ERROR: invalid system repo names JSON\n")
        os.exit(1)
    end
end
pos = pos + 1
skip_space()
if pos ~= #system_repo_names_json + 1 then
    io.stderr:write("USER ERROR: invalid system repo names JSON\n")
    os.exit(1)
end
merged.repos = {}
for k, v in pairs(seed.repos or {}) do merged.repos[k] = v end
for k, v in pairs(user.repos or {}) do
    -- a repo literally named github/artifact would steal package pins
    -- past the badge-based collision guard in install_artifacts
    if k == "artifact" or k == "github" then
        io.stderr:write("USER ERROR: $.repos." .. k
            .. ": repo name is reserved for artifact provenance badges\n")
        os.exit(1)
    end
    if system_repos[k] or merged.repos[k] ~= nil then
        io.stderr:write("USER ERROR: repos are append-only: cannot redefine " .. k .. "\n")
        os.exit(1)
    end
    -- A user repo with mirror/branches but no src directory would lock
    -- fine but fetch from the SYSTEM mirror (wrong URL, 404 at apply).
    if type(v) == "table" and (v.mirror ~= nil or v.branches ~= nil)
        and (v.src == nil or v.src == "") then
        io.stderr:write("USER ERROR: $.repos." .. k
            .. ": remote user repos cannot be fetched yet: give the repo a src directory\n")
        os.exit(1)
    end
    merged.repos[k] = v
end

-- Validate what we consume: the merged packages/files/repos/config view
-- (covers user AND seed content), plus a top-level unknown-key check on the
-- raw USER config (typos there stay loud; the seed is governed by the system
-- schema and its extra keys are simply not ours).
local errs = {}
for k in pairs(user) do
    if k ~= "packages" and k ~= "files" and k ~= "repos" and k ~= "config"
        and k ~= "fetch" and k ~= "artifacts" then
        errs[#errs + 1] = "$." .. k .. ": unknown key (typo?)"
    end
end
local validation = { packages = merged.packages }
if next(merged.files) ~= nil then validation.files = merged.files end
if next(merged.repos) ~= nil then validation.repos = merged.repos end
if next(merged.config) ~= nil then validation.config = merged.config end
if next(merged.fetch) ~= nil then validation.fetch = merged.fetch end
if user.artifacts ~= nil then validation.artifacts = user.artifacts end
for _, e in ipairs(validate.validateUser(validation)) do errs[#errs + 1] = e end
if #errs > 0 then
    for _, e in ipairs(errs) do io.stderr:write("SCHEMA ERROR: " .. e .. "\n") end
    os.exit(1)
end

-- files src entries: inline the host file's bytes as base64 (the JSON
-- handoff to the Go side is text-only). src was declared relative to the
-- config that owns it; merged.files holds references into these tables, so
-- mutating entries here updates the merged view. Runs AFTER validation:
-- the src/content/link XOR and type checks must see the raw entry first.
-- fetch: prefixed srcs are NOT inlined here (the fetch tree does not exist
-- until the Go side resolves it) — they pass through for Go staging.
local function inline_src(files, cfg_path)
    local cdir = cfg_path ~= "" and (cfg_path:match("^(.*)/[^/]+$") or ".")
    for name, f in pairs(files or {}) do
        if type(f) == "table" and type(f.src) == "string"
            and f.src:sub(1, 6) ~= "fetch:" then
            local p = f.src
            if p:sub(1, 1) ~= "/" then
                p = (cdir or ".") .. "/" .. p
            end
            local h = io.open(p, "rb")
            if not h then
                io.stderr:write("USER ERROR: files." .. name
                    .. ".src: cannot read " .. p .. "\n")
                os.exit(1)
            end
            f.content = b64.encode(h:read("*a"))
            h:close()
            f.encoding = "base64"
            f.src = nil
        end
    end
end
inline_src(seed.files, system_path)
inline_src(user.files, user_path)

local repo_names = {}
for name in pairs(merged.repos or {}) do repo_names[#repo_names + 1] = name end
table.sort(repo_names)
local repos = {}
for _, name in ipairs(repo_names) do
    local r = merged.repos[name]
    repos[#repos + 1] = {
        name = name,
        type = r.type,
        mirror = r.mirror,
        branches = r.branches,
        src = r.src,
    }
end

-- settings actions: every merged config namespace dispatches to a registered
-- writer (settings.lua). Handlers compute argv only; the Go executor runs
-- them after farm activation. Unknown namespace = loud typo error, since the
-- config subtree itself is free-form "any" in both schemas.
local ok_settings, acts_or_err = pcall(settings.actions, merged.config)
if not ok_settings then
    io.stderr:write("USER ERROR: " .. tostring(acts_or_err) .. "\n")
    os.exit(1)
end

-- #105: artifacts are their own lock (sha mandatory). ~/ is absolutized
-- here so the Go side never guesses a base directory; validation already
-- restricted src to https:// | / | ~/.
local arts = nil
if user.artifacts and #user.artifacts > 0 then
    local home_env = os.getenv("HOME") or ""
    arts = {}
    for i, a in ipairs(user.artifacts) do
        local b = { name = a.name, src = a.src, sha256 = a.sha256 }
        if a.version then b.version = a.version end
        if a.path then b.path = a.path end
        if a.release then b.release = a.release end
        if b.src and b.src:sub(1, 2) == "~/" then b.src = home_env .. b.src:sub(2) end
        arts[i] = b
    end
end

print(json.encode({
    packages = merged.packages or {},
    -- empty Lua tables encode as [] not {}: the Go decoder wants a map,
    -- so omit the key entirely when there are no files.
    files = next(merged.files) ~= nil and merged.files or nil,
    fetch = next(merged.fetch) ~= nil and merged.fetch or nil,
    repos = repos,
    settings = #acts_or_err > 0 and acts_or_err or nil,
    artifacts = arts,
}))
