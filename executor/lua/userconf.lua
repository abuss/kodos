-- userconf.lua — merge a system-seeded user environment with a user config.
-- Arguments: system config, optional user config, username, JSON system repo names.
local validate = require("validate")
local json = require("json")
local b64 = require("b64")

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
-- shape (config/services/dotfiles there are the system home layer, consumed
-- by system apply, never by us — we only read packages/files/repos). Its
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

-- Validate what we consume: the merged packages/files/repos triple (covers
-- user AND seed content), plus a top-level unknown-key check on the raw
-- USER config (typos there stay loud; the seed is governed by the system
-- schema and its extra keys are simply not ours).
local errs = {}
for k in pairs(user) do
    if k ~= "packages" and k ~= "files" and k ~= "repos" then
        errs[#errs + 1] = "$." .. k .. ": unknown key (typo?)"
    end
end
local validation = { packages = merged.packages }
if next(merged.files) ~= nil then validation.files = merged.files end
if next(merged.repos) ~= nil then validation.repos = merged.repos end
for _, e in ipairs(validate.validateUser(validation)) do errs[#errs + 1] = e end
if #errs > 0 then
    for _, e in ipairs(errs) do io.stderr:write("SCHEMA ERROR: " .. e .. "\n") end
    os.exit(1)
end

-- files src entries: inline the host file's bytes as base64 (the JSON
-- handoff to the Go side is text-only). src was declared relative to the
-- config that owns it; merged.files holds references into these tables, so
-- mutating entries here updates the merged view. Runs AFTER validation:
-- the src/content XOR and type checks must see the raw entry first.
local function inline_src(files, cfg_path)
    local cdir = cfg_path ~= "" and (cfg_path:match("^(.*)/[^/]+$") or ".")
    for name, f in pairs(files or {}) do
        if type(f) == "table" and type(f.src) == "string" then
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

print(json.encode({
    packages = merged.packages or {},
    -- empty Lua tables encode as [] not {}: the Go decoder wants a map,
    -- so omit the key entirely when there are no files.
    files = next(merged.files) ~= nil and merged.files or nil,
    repos = repos,
}))
