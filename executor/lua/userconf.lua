-- userconf.lua — merge a system-seeded user environment with a user config.
-- Arguments: system config, optional user config, username, JSON system repo names.
local validate = require("validate")
local json = require("json")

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

local merged = {}
if user.packages ~= nil then merged.packages = user.packages
else merged.packages = seed.packages end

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
    merged.repos[k] = v
end

local validation = {}
for k, v in pairs(seed) do validation[k] = v end
for k, v in pairs(user) do validation[k] = v end
validation.packages = merged.packages
if next(merged.files) ~= nil then validation.files = merged.files else validation.files = nil end
if next(merged.repos) ~= nil then validation.repos = merged.repos else validation.repos = nil end
local errs = validate.validateUser(validation)
if #errs > 0 then
    for _, e in ipairs(errs) do io.stderr:write("SCHEMA ERROR: " .. e .. "\n") end
    os.exit(1)
end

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
