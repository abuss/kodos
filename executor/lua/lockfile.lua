-- lockfile.lua — version lock (NEXT.md step 4): resolve the install set
-- against real distro indexes and emit generation-N.json: EVERY package
-- (config requests AND the full dependency closure, locked via the repo's
-- static apk-tools against the same snapshots) pinned to the exact
-- version+checksum found in the index. The executor installs EXACTLY
-- these; rollback = activate an older generation file.
--
-- Usage: lua lockfile.lua <generation-number> <APKINDEX|<repo>.desc...> -- <config.lua> [layer.lua ...]
--        lua lockfile.lua <generation-number> --consume <lock.json> -- <config.lua> [layer.lua ...]  (#103)
--        lua lockfile.lua --install-set -- <config.lua> [layer.lua ...]                              (#103)
-- Index input: extracted apk index text (`tar -xzOf main.apkindex.tar.gz APKINDEX`),
-- or .tar.gz directly (auto-extracted via tar). ALPM (arch) sync DBs: pass the
-- extracted `desc` member text named after its repo (core.desc, extra.desc);
-- detected by format, closure resolved internally (no apk-tools needed).
-- Output: JSON on stdout.
--
-- Deviation from the GENERATION_STORAGE_SUMMARY sketch (docs/history/): packages map to
-- {version, checksum} records (the IR {name,version,checksum} hook), and
-- timestamp/config_hash are omitted HERE so this output is byte-deterministic
-- from a given index snapshot; the executor stamps those at creation time.
local resolve = require("resolve")
local validate = require("validate")
local json = require("json")
local alpm = require("alpm")
local debindex = require("debindex")

-- parse one apk index (stanza-per-package; P=name V=version C=checksum,
-- single-letter field keys, blank-line separated)
local function parse_apk_index(text, into)
    local cur = {}
    local function commit()
        if cur.P then
            into[cur.P] = { version = cur.V, checksum = cur.C }
        end
        cur = {}
    end
    for line in (text .. "\n\n"):gmatch("([^\n]*)\n") do
        if line == "" then
            commit()
        else
            local k, v = line:match("^([A-Z]):(.*)$")
            if k then cur[k] = v end
        end
    end
    commit()
end

local function read_text(path)
    if path:match("%.tar%.gz$") then
        local h = assert(io.popen("tar -xzOf '" .. path .. "' APKINDEX"),
                         "cannot extract APKINDEX from " .. path)
        local t = h:read("*a")
        h:close()
        return t
    end
    return assert(io.open(path)):read("*a")
end

local function read_index(path)
    local pkgs = {}
    parse_apk_index(read_text(path), pkgs)
    return pkgs
end

-- ====== CLI ======
-- #103: --install-set mode (record side): print the config's requested
-- names as JSON, config only — no indexes, no closure. Arch+deb: the
-- lock lifecycle covers both; alpine still needs the KODOS_APK binary the
-- lock command deliberately doesn't wire (consume mode says the same for apply).
if arg[1] == "--install-set" then
    local sep0
    for i = 1, #arg do
        if arg[i] == "--" then sep0 = i break end
    end
    if not sep0 or sep0 == 1 then
        print("usage: lua lockfile.lua --install-set -- <config.lua> [layer.lua ...]")
        os.exit(1)
    end
    local cfiles = {}
    for i = sep0 + 1, #arg do cfiles[#cfiles + 1] = arg[i] end
    local conf = resolve.load(cfiles)
    local serrs = validate.validate(conf)
    if #serrs > 0 then
        for _, e in ipairs(serrs) do io.stderr:write("SCHEMA ERROR: " .. e .. "\n") end
        os.exit(1)
    end
    local backend = resolve.backend_for(conf)
    if backend.name ~= "arch" and backend.name ~= "deb" then
        io.stderr:write("LOCK ERROR: lock lifecycle supports arch and deb only\n")
        os.exit(1)
    end
    local inames = resolve.install_set(conf, backend, false)
    table.sort(inames)
    print(json.encode({ requested = inames }))
    return
end

local sep
for i = 1, #arg do
    if arg[i] == "--" then sep = i break end
end
if not sep or sep < 3 then
    print("usage: lua lockfile.lua <generation> [-noboot] <APKINDEX...> -- <config.lua> [layer.lua ...]")
    print("       lua lockfile.lua <generation> --consume <lock.json> -- <config.lua> [layer.lua ...]")
    os.exit(1)
end
-- -noboot (used by the wants lock: kodos shell, user apply): do NOT join
-- the backend base/kernel/bootloader sets. A wants profile boots nothing;
-- on arch that injection cost 300+MB (linux, firmware, base meta and its
-- binutils, grub...) per user profile. Genuine deps of the requested
-- names still arrive through the closure.
local noboot = false
for i = 2, sep - 1 do
    if arg[i] == "-noboot" then noboot = true end
end
local generation = assert(tonumber(arg[1]), "generation number must be an integer")
-- #103: --consume <lock.json> mode — the lock IS the closure: no indexes,
-- no solver. The flag+path occupy arg[2..3]; they are not index paths.
local consume
if arg[2] == "--consume" then
    consume = arg[3]
    if not consume then
        io.stderr:write("LOCK ERROR: --consume needs a lock.json path\n")
        os.exit(1)
    end
end
local index, allrec, ipaths = {}, {}, {}
local archMode = false
local debMode = false
for i = (consume and 4 or 2), sep - 1 do
    if arg[i] ~= "-noboot" then
        ipaths[#ipaths + 1] = arg[i]
        local text = read_text(arg[i])
        if alpm.is_alpm(text) then
            archMode = true
            local repo = (arg[i]:match("([^/]-)%.%w+$") or arg[i]):match("([^/]+)$")
            for name, rec in pairs(alpm.parse(text, repo)) do
                if not index[name] then index[name] = rec end
            end
        elseif debindex.is_deb_packages(text) then
            debMode = true
            -- plain gunzipped Packages text; first index wins (same order
            -- rule as the apk path below)
            for name, rec in pairs(debindex.parse(text)) do
                if not index[name] then index[name] = rec end
            end
        else
            for name, rec in pairs(read_index(arg[i])) do
                allrec[name .. "|" .. rec.version] = rec.checksum
                -- first index wins (apk resolution order: repos later in the file
                -- are lower priority; pass main before community)
                if not index[name] then index[name] = rec end
            end
        end
    end
end
local cfiles = {}
for i = sep + 1, #arg do cfiles[#cfiles + 1] = arg[i] end

local conf = resolve.load(cfiles)
local serrs = validate.validate(conf)
if #serrs > 0 then
    for _, e in ipairs(serrs) do io.stderr:write("SCHEMA ERROR: " .. e .. "\n") end
    os.exit(1)
end
local backend = resolve.backend_for(conf)

-- ====== exact-version pins (#20) ======
-- {repo, name, version} entries pin the lock to that exact version:
-- fail-loud everywhere, no silent slide, and repos that cannot be locked
-- offline (aur/flatpak) refuse the pin instead of ignoring it. name+repo
-- is the unique fingerprint of package entries in a merged config
-- (partitions and users carry a name but no repo).
local pinset = {}
local function walk(t)
    for _, v in pairs(t) do
        if type(v) == "table" then
            if type(v.name) == "string" and type(v.repo) == "string" then
                if type(v.version) == "string" then
                    if v.repo == "base" then
                        pinset[v.name] = v.version -- layering: last write wins
                    else
                        io.stderr:write(("LOCK ERROR: version pins not supported for repo=%s (%s)\n")
                                        :format(v.repo, v.name))
                        os.exit(1)
                    end
                end
            else
                walk(v)
            end
        end
    end
end
walk(conf)

-- ====== #103: consume mode — reproduce a recorded lock, no indexes ======
if consume then
    -- consumption gate: arch+deb, BEFORE anything else (a lock on an
    -- unsupported host is never a silent live fallback)
    if backend.name ~= "arch" and backend.name ~= "deb" then
        io.stderr:write("LOCK ERROR: lock consumption supports arch and deb only "
                        .. "(run 'kodos lock unlock' to go back to live resolve)\n")
        os.exit(1)
    end
    local h, oerr = io.open(consume)
    if not h then
        io.stderr:write("LOCK ERROR: malformed lockfile: " .. tostring(oerr) .. "\n")
        os.exit(1)
    end
    local text = h:read("*a")
    h:close()
    local lock = json.decode(text)
    local why
    if type(lock) ~= "table" then
        why = "not a JSON object"
    elseif lock.schema_version ~= 1 then
        why = "schema_version " .. tostring(lock.schema_version)
    elseif lock.kind ~= "kodos-lock" then
        why = "kind " .. tostring(lock.kind)
    elseif lock.distro ~= backend.name then
        why = "distro " .. tostring(lock.distro) .. " (host is " .. backend.name .. ")"
    end
    if why then
        io.stderr:write("LOCK ERROR: malformed lockfile: " .. why .. "\n")
        os.exit(1)
    end
    local names = resolve.install_set(conf, backend, false)
    local reqset, nameset = {}, {}
    for _, n in ipairs(lock.requested or {}) do reqset[n] = true end
    for _, n in ipairs(names) do nameset[n] = true end
    local drift
    for _, n in ipairs(names) do
        if not reqset[n] or not (lock.packages or {})[n] then
            drift = ("config requests %s but the lock has no entry (run 'kodos lock update')"):format(n)
            break
        end
    end
    if not drift then
        for _, n in ipairs(lock.requested or {}) do
            if not nameset[n] then
                drift = ("config no longer requests %s but the lock carries it (run 'kodos lock update')"):format(n)
                break
            end
        end
    end
    if not drift then
        -- pinset holds only repo=base version pins (the walk above rejects
        -- anything else); a pin the lock disagrees with is config drift
        for n, want in pairs(pinset) do
            local rec = (lock.packages or {})[n]
            if rec and rec.version ~= want then
                drift = ("lock pins %s=%s but config pins %s=%s (run 'kodos lock update')"):format(n, rec.version, n, want)
                break
            end
        end
    end
    if drift then
        io.stderr:write("LOCK ERROR: " .. drift .. "\n")
        os.exit(1)
    end
    local kernel_variant, kpkgs = resolve.kernel(conf, backend)
    local kernel = ""
    if kpkgs and kpkgs[1] and lock.packages[kpkgs[1]] then
        kernel = kpkgs[1] .. "-" .. lock.packages[kpkgs[1]].version
    end
    local total = 0
    for _ in pairs(lock.packages) do total = total + 1 end
    print(json.encode({
        schema_version = 1,
        kind = "kodos-generation",
        generation = generation,
        distro = backend.name,
        kernel_variant = kernel_variant or "",
        kernel = kernel,
        packages = lock.packages,
        flatpak = resolve.flatpak_plan(conf),
        locked_count = total,
        requested_count = #names,
        requested = names,
    }))
    return
end

-- resolve + lock every distro package name
local names, dropped = resolve.install_set(conf, backend, noboot)
local missing, locked = 0, {}
-- deb: the closure resolves requests itself (a request may be a virtual
-- name provided by another package), so the per-name gate below does not
-- apply; closure errors are fatal and missing stays 0
if not debMode then
    for _, n in ipairs(names) do
        local rec = index[n]
        if not rec or not rec.version then
            io.stderr:write("LOCK ERROR: " .. n .. " not found in indexes\n")
            missing = missing + 1
        else
            locked[n] = { version = rec.version, checksum = rec.checksum }
        end
    end
end

-- apk path: swap the pinned version in BEFORE the name=version request
-- list is built; apk --simulate honors those requests and resolves deps
-- against the pinned set, so closure consistency stays apk's job.
if not archMode then
    for n, want in pairs(pinset) do
        if locked[n] then
            local chc = allrec[n .. "|" .. want]
            if not chc then
                io.stderr:write(("LOCK ERROR: pin %s=%s not in index snapshots\n"):format(n, want))
                os.exit(1)
            end
            locked[n] = { version = want, checksum = chc }
        end
    end
end

-- ====== closure lock ======
-- config names are REQUESTS, not a closure: busybox/musl/so: providers
-- arrive only via depends. Lock the FULL closure: arch resolves it with
-- alpm.lua against exactly these DB snapshots (no external tool); apk uses
-- the same solver the executor uses (the repo's static apk-tools),
-- simulating the pinned request set against exactly these index snapshots
-- (packaged as file:// repos). Every package the machine needs ends up
-- pinned; the executor then re-resolves live and hard-errors on any
-- version drift.
if debMode then
    local ok, res = pcall(debindex.closure, names, index)
    if not ok then
        io.stderr:write("LOCK ERROR: " .. tostring(res) .. "\n")
        os.exit(1)
    end
    locked = res
    -- deb index snapshots carry only the current version per package: a pin
    -- is an assertion that the repo still ships exactly that version
    for n, want in pairs(pinset) do
        if locked[n] and locked[n].version ~= want then
            io.stderr:write(("LOCK ERROR: deb index carries %s=%s but config pins %s=%s\n")
                            :format(n, locked[n].version, n, want))
            os.exit(1)
        end
    end
elseif archMode then
    local ok, res = pcall(alpm.closure, names, index)
    if not ok then
        io.stderr:write("LOCK ERROR: " .. tostring(res) .. "\n")
        os.exit(1)
    end
    locked = res
    -- arch sync DBs carry only the current version per package: a pin is
    -- an assertion that the repo still ships exactly that version.
    for n, want in pairs(pinset) do
        if locked[n] and locked[n].version ~= want then
            io.stderr:write(("LOCK ERROR: arch index carries %s=%s but config pins %s=%s\n")
                            :format(n, locked[n].version, n, want))
            os.exit(1)
        end
    end
else
local apkbin = os.getenv("KODOS_APK") or "../../vm/apk-tools-static"
if not io.open(apkbin) then
    io.stderr:write("LOCK ERROR: closure lock needs static apk-tools "
                    .. "(KODOS_APK=/path, looked in " .. apkbin .. ")\n")
    os.exit(1)
end
local function sh(cmd)
    local ok = os.execute(cmd)
    if ok ~= true and ok ~= 0 then error("command failed: " .. cmd, 0) end
end

local tmp = (os.getenv("TMPDIR") or "/tmp") .. "/kodos-lock-"
            .. tostring(os.time()) .. "-" .. tostring(math.random(100000))
sh(("mkdir -p '%s/db/lib/apk/db' '%s/db/etc/apk'"):format(tmp, tmp))
sh(("touch '%s/db/lib/apk/db/installed' '%s/db/etc/apk/world'"):format(tmp, tmp))
local repoArgs = {}
for i, path in ipairs(ipaths) do
    -- apk fetches <repo>/<arch>/APKINDEX.tar.gz and wants the member named
    -- APKINDEX; arch is fixed x86_64 because the vendored static apk-tools is
    local rdir = tmp .. "/r" .. i
    sh(("mkdir -p '%s/x86_64' '%s/stage'"):format(rdir, tmp))
    if path:match("%.tar%.gz$") then
        sh(("cp '%s' '%s/x86_64/APKINDEX.tar.gz'"):format(path, rdir))
    else
        sh(("cp '%s' '%s/stage/APKINDEX' && tar -czf '%s/x86_64/APKINDEX.tar.gz' -C '%s/stage' APKINDEX"):
            format(path, tmp, rdir, tmp))
    end
    repoArgs[#repoArgs + 1] = "-X file://" .. rdir
end
local pins = {}
for name, rec in pairs(locked) do pins[#pins + 1] = name .. "=" .. rec.version end
table.sort(pins) -- stable argument order -> deterministic simulate output
local h = assert(io.popen(("'%s' --root '%s/db' --no-cache --allow-untrusted %s "
                          .. "add --simulate %s 2>/dev/null"):
    format(apkbin, tmp, table.concat(repoArgs, " "), table.concat(pins, " "))))
local simout = h:read("*a")
h:close()
sh(("rm -rf '%s'"):format(tmp))

local closure = 0
for line in simout:gmatch("[^\n]+") do
    local i = line:find(") Installing ", 1, true)
    if i then
        local name, ver = line:sub(i + 13):match("^(%S+)%s+%((.-)%)")
        if locked[name] then
            closure = closure + 1 -- already pinned as a request
        else
            local chc = allrec[name .. "|" .. ver]
            if not chc then
                io.stderr:write(("LOCK ERROR: dep %s-%s resolved by apk is not "
                                 .. "in the index snapshots\n"):format(name, ver))
                os.exit(1)
            end
            locked[name] = { version = ver, checksum = chc }
            closure = closure + 1
        end
    end
end
if closure == 0 then
    io.stderr:write("LOCK ERROR: apk closure resolve produced nothing:\n" .. simout)
    os.exit(1)
end
end -- else (apk closure path)

-- flatpak apps cannot be version-locked offline (Flathub is the authority);
-- recorded as floating ids until an online lock exists
local fp = resolve.flatpak_plan(conf)

if missing > 0 then
    io.stderr:write(string.format("%d/%d names could not be locked\n",
                                  missing, #names))
    os.exit(1)
end

local kernel_variant, kpkgs
if not noboot then
    kernel_variant, kpkgs = resolve.kernel(conf, backend)
end
local reqnames = {}
for _, n in ipairs(names) do reqnames[#reqnames + 1] = n end
table.sort(reqnames) -- stable array order -> deterministic output
local total = 0
for _ in pairs(locked) do total = total + 1 end
print(json.encode({
    schema_version = 1,
    kind = "kodos-generation",
    generation = generation,
    distro = backend.name,
    kernel_variant = kernel_variant or "",
    kernel = kpkgs and kpkgs[1] and (kpkgs[1] .. "-" .. locked[kpkgs[1]].version) or "",
    packages = locked,
    flatpak = fp,
    locked_count = total,      -- full closure (requests + deps)
    requested_count = #names,  -- config-declared names before apk closure
    requested = reqnames,      -- #103: the same names, sorted
}))
if #dropped > 0 then
    io.stderr:write("dropped by backend: " .. table.concat(dropped, ", ") .. "\n")
end
