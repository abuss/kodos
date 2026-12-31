-- test-lock.lua — version lock against REAL index snapshots.
-- Needs extracted apkindex text (regen after drift):
--   for r in main community; do curl -sf \
--     "https://dl-cdn.alpinelinux.org/alpine/v3.24/$r/x86_64/APKINDEX.tar.gz" \
--     | tar -xzO APKINDEX > /tmp/opencode/$r-324.apkindex; done
local IDX = { "/tmp/opencode/main-324.apkindex", "/tmp/opencode/community-324.apkindex" }
local have_idx = true
for _, p in ipairs(IDX) do
    local f = io.open(p)
    if not f then
        print("note: missing index " .. p .. " (see header for the curl|tar recipe); index sections skip")
        have_idx = false
        break
    end
    f:close()
end

local function run(...)
    if os.getenv("KODOS_INPROCESS") == "1" then
        local args = {}
        for _, s in ipairs({ ... }) do
            for w in s:gmatch("%S+") do args[#args + 1] = w end
        end
        return kodos_run("lockfile.lua", unpack(args)), true -- Lua 5.1: table.unpack is just unpack
    end
    local cmd = (os.getenv("KODOS_LUA_CMD") or "lua") .. " lockfile.lua " .. table.concat({ ... }, " ")
    local h = assert(io.popen(cmd))
    local out = h:read("*a")
    local ok = h:close()
    return out, ok
end

-- ====== positive: layered eszkoz, generation 7 ======
if have_idx then
local out, ok = run("7 " .. IDX[1] .. " " .. IDX[2]
                    .. " -- ../../example/eszkoz/system.lua ../../example/eszkoz/layers/machine.lua ../../example/eszkoz/layers/user.lua")
assert(ok, "lockfile failed:\n" .. out)

assert(out:find('"generation": 7', 1, true))
assert(out:find('"kind": "kodos-generation"', 1, true))
assert(out:find('"distro": "alpine"', 1, true))
assert(out:find('"kernel": "linux-lts-6', 1, true), "kernel not pinned")

-- every locked package carries BOTH version and checksum, and the counts
-- agree with the reported locked_count. Closure lock: locked_count covers
-- the full apk closure (requests + transitive deps), far above the requests.
local n = tonumber(out:match('"locked_count": (%d+)'))
local req = tonumber(out:match('"requested_count": (%d+)'))
assert(n and n > 400, "locked_count suspicious: " .. tostring(n))
assert(req and req < n / 3, ("closure lock looks off: %d locked vs %d requested"):format(n, req))
local vers, checs = 0, 0
for _ in out:gmatch('"version": "') do vers = vers + 1 end
for _ in out:gmatch('"checksum": "') do checs = checs + 1 end
assert(vers == n and checs == n,
       ("counts: %d names, %d versions, %d checksums"):format(n, vers, checs))
-- transitive deps pinned too (neither name appears in any config layer)
assert(out:find('"libcrypto3": {', 1, true), "closure lock: dep libcrypto3 not pinned")
assert(out:find('"dbus-libs": {', 1, true), "closure lock: dep dbus-libs not pinned")
-- #103: the resolve output now carries the requested names (sorted array)
assert(out:find('"requested": %[%s*"', 1), "resolve output must list requested names")

-- distro-name locking (canonical mapping applied BEFORE locking) and
-- layering honored: clang20 (not clang19) locked, cups gone, tz/locale
-- backend packages pinned
assert(out:find('"clang20": {', 1, true))
assert(not out:find('"clang19"', 1, true))
assert(not out:find('"cups"', 1, true), "disabled service must not lock packages")
assert(out:find('"musl-locales": {', 1, true))
assert(out:find('"linux-firmware": {', 1, true))

-- ====== determinism: same index -> byte-identical lock ======
local again = run("7 " .. IDX[1] .. " " .. IDX[2]
                  .. " -- ../../example/eszkoz/system.lua ../../example/eszkoz/layers/machine.lua ../../example/eszkoz/layers/user.lua")
assert(out == again, "lock output is not deterministic")

-- ====== negative: a name the index does not have must abort ======
local f = assert(io.open("_scratch_lock.lua", "w"))
f:write('return { packages = { { repo = "base", name = "pkg-that-does-not-exist-xyz" } } }')
f:close()
local err, bad
if os.getenv("KODOS_INPROCESS") == "1" then
    local ok, e = pcall(kodos_run, "lockfile.lua",
        "0", IDX[1], IDX[2], "--", "../../example/eszkoz/system.lua", "_scratch_lock.lua")
    err = ok and "" or tostring(e)
    bad = ok  -- ok=false means script aborted (expected); bad=false => assert(not bad) passes
else
    local h = assert(io.popen((os.getenv("KODOS_LUA_CMD") or "lua") .. " lockfile.lua 0 " .. IDX[1] .. " " .. IDX[2]
                              .. " -- ../../example/eszkoz/system.lua _scratch_lock.lua 2>&1"))
    err = h:read("*a")
    bad = h:close()
end
os.remove("_scratch_lock.lua")
assert(not bad, "missing package must abort the lock")
assert(err:find("pkg-that-does-not-exist-xyz not found in indexes", 1, true))

-- ====== local repo: dummy from vm/repo/x86_64/APKINDEX.tar.gz locks ======
local vmrepo = "../../vm/repo/x86_64/APKINDEX.tar.gz"
local rf = io.open(vmrepo)
if not rf then
    -- build the fixture repo hermetically using the vendored apk-tools-static
    local ok = os.execute("sh ../../build/mkrepo.sh >/dev/null 2>&1")
    assert(ok == true or ok == 0, "build/mkrepo.sh failed")
    rf = io.open(vmrepo)
    assert(rf, "vm/repo/x86_64/APKINDEX.tar.gz missing even after mkrepo.sh")
end
rf:close()
local f_dummy = assert(io.open("_scratch_dummy.lua", "w"))
f_dummy:write('return { packages = { { repo = "base", name = "dummy" } } }')
f_dummy:close()
local dout, dok = run("0 " .. vmrepo .. " " .. IDX[1] .. " " .. IDX[2]
                      .. " -- ../../example/eszkoz/system.lua _scratch_dummy.lua")
os.remove("_scratch_dummy.lua")
assert(dok, "dummy lock failed:\n" .. dout)
assert(dout:find('"dummy": {', 1, true), "dummy not in lock output")
assert(dout:find('"version": "1.0-r0"', 1, true), "dummy version not 1.0-r0")
print("PASS: local repo lock (dummy 1.0-r0 pinned from vm/repo)")

-- ====== #20: exact-version pins ({repo, name, version}) ======
local f_pin = assert(io.open("_scratch_pin.lua", "w"))
f_pin:write('return { packages = { { repo = "base", name = "dummy", version = "1.0-r0" } } }')
f_pin:close()
local pt, pok = run("0 " .. vmrepo .. " " .. IDX[1] .. " " .. IDX[2]
                    .. " -- ../../example/eszkoz/system.lua _scratch_pin.lua")
os.remove("_scratch_pin.lua")
assert(pok, "exact-pin lock failed:\n" .. pt)
assert(pt:find('"dummy": {', 1, true) and pt:find('"version": "1.0-r0"', 1, true),
       "exact pin must lock the named version")

local f_badpin = assert(io.open("_scratch_pin.lua", "w"))
f_badpin:write('return { packages = { { repo = "base", name = "dummy", version = "9.9-r9" } } }')
f_badpin:close()
local perr, pbad
if os.getenv("KODOS_INPROCESS") == "1" then
    local ok, e = pcall(kodos_run, "lockfile.lua",
        "0", vmrepo, IDX[1], IDX[2], "--", "../../example/eszkoz/system.lua", "_scratch_pin.lua")
    perr = ok and "" or tostring(e)
    pbad = ok
else
    local h = assert(io.popen((os.getenv("KODOS_LUA_CMD") or "lua") .. " lockfile.lua 0 " .. vmrepo .. " "
                              .. IDX[1] .. " " .. IDX[2] .. " -- ../../example/eszkoz/system.lua _scratch_pin.lua 2>&1"))
    perr = h:read("*a")
    pbad = h:close()
end
os.remove("_scratch_pin.lua")
assert(not pbad, "pin absent from index snapshots must abort the lock")
assert(perr:find("pin dummy=9.9-r9 not in index snapshots", 1, true))
print("PASS: exact-version pins (honored + fail-loud on missing pin)")

print("PASS: version lock (" .. n .. " pkgs pinned, deterministic, strict)")
end -- have_idx

-- ====== #103: lock lifecycle modes (no indexes needed) ======
local jsonl = require("json")

-- json.decode basics first: the consume mode (and these fixtures) lean on it
assert(jsonl.decode('{"a":1}').a == 1, "decode: integer")
assert(jsonl.decode('{"n":-3,"f":1.5}').n == -3, "decode: negative")
assert(jsonl.decode('{"n":-3,"f":1.5}').f == 1.5, "decode: float")
assert(jsonl.decode('[1,2,3]')[2] == 2, "decode: array")
assert(jsonl.decode('{"c":{"d":"e"}}').c.d == "e", "decode: nested")
assert(jsonl.decode('"hi\\"there"') == 'hi"there', "decode: escaped quote")
assert(jsonl.decode('"nl\\n"') == "nl\n", "decode: escaped newline")
assert(jsonl.decode('"sl\\\\x"') == "sl\\x", "decode: escaped backslash")
assert(jsonl.decode('{"b":true}')["b"] == true, "decode: boolean")
assert(jsonl.decode('[{"x":"y"}]')[1].x == "y", "decode: array of objects")
assert(jsonl.decode('"\\u0041"') == "A", "decode: \\u escape")
assert(jsonl.decode("not json") == nil, "decode: malformed returns nil")

-- one helper for both run modes: returns (output, ok); failures carry the
-- error text (stderr captured in popen mode, pcall message in-process)
local function lockrun(...)
    local args = { ... }
    if os.getenv("KODOS_INPROCESS") == "1" then
        local ok, res = pcall(kodos_run, "lockfile.lua", unpack(args))
        if ok then return res, true end
        return tostring(res), false
    end
    local h = assert(io.popen((os.getenv("KODOS_LUA_CMD") or "lua")
                              .. " lockfile.lua " .. table.concat(args, " ") .. " 2>&1"))
    local out = h:read("*a")
    local ok = h:close()
    return out, ok == true or ok == 0
end

local function write_json103(path, value)
    local f = assert(io.open(path, "w"))
    f:write(jsonl.encode(value))
    f:close()
end

-- eszkoz base config is the alpine fixture; the arch backend comes from a
-- scratch layer flipping repos.base.type (the test-validate.lua pattern)
local ESZ = "../../example/eszkoz/system.lua"
local f_arch = assert(io.open("_scratch_arch103.lua", "w"))
f_arch:write('return { repos = { base = { type = "arch", '
             .. 'mirror = "https://mirror.rackspace.com/archlinux", '
             .. 'branches = { "core", "extra" } } } }')
f_arch:close()

-- ====== --install-set: requested names, config only, arch+deb ======
-- alpine config: the record-side gate rejects it
local aout, aok = lockrun("--install-set", "--", ESZ)
assert(not aok, "install-set must reject backends without lock lifecycle")
assert(aout:find("lock lifecycle supports arch and deb only", 1, true), aout)

-- arch layer (eszkoz base + repos.base.type flip): succeeds, names out
local cout0, cok0 = lockrun("--install-set", "--", ESZ, "_scratch_arch103.lua")
assert(cok0, "install-set (arch layer) failed: " .. cout0)
local anames = jsonl.decode(cout0).requested
assert(type(anames) == "table" and #anames > 5, "install-set requested list looks wrong")
local seenar = {}
for _, nm in ipairs(anames) do seenar[nm] = true end
assert(seenar["base"], "install-set must include backend base packages")
assert(seenar["linux"], "install-set must include the arch kernel")

-- ====== --consume: the lock IS the closure ======
local apkgs = {}
for _, nm in ipairs(anames) do apkgs[nm] = { version = "1.0-r0", checksum = "abc" } end
local base_lock = { schema_version = 1, kind = "kodos-lock", distro = "arch",
                    requested = anames, packages = apkgs }
write_json103("_scratch_lock103.json", base_lock)

-- happy path: packages echoed verbatim, kernel stamped from the lock
local cout, cok = lockrun("7", "--consume", "_scratch_lock103.json", "--", ESZ, "_scratch_arch103.lua")
assert(cok, "consume happy path failed: " .. cout)
local gen = jsonl.decode(cout)
assert(gen.kind == "kodos-generation", "consume output kind")
assert(gen.distro == "arch", "consume output distro")
assert(#gen.requested == #anames, "consume echoes requested")
local npkg = 0
for k2, v in pairs(gen.packages) do
    npkg = npkg + 1
    assert(v.version == "1.0-r0" and v.checksum == "abc", "verbatim pin " .. k2)
end
assert(npkg == #anames, "package count echoed")
-- arch default kernel = linux; stamped from the lock's version
assert(gen.kernel == "linux-1.0-r0", "kernel stamp: " .. tostring(gen.kernel))
-- determinism: same inputs -> byte-identical output
local cout2 = lockrun("7", "--consume", "_scratch_lock103.json", "--", ESZ, "_scratch_arch103.lua")
assert(cout == cout2, "consume output not deterministic")

-- consume on an alpine host: the consumption gate fires before the lock is
-- even read, so the fixture's contents are irrelevant
write_json103("_scratch_lock_al.json",
              { schema_version = 1, kind = "kodos-lock", distro = "alpine",
                requested = {}, packages = {} })
local gout, gok = lockrun("7", "--consume", "_scratch_lock_al.json", "--", ESZ)
assert(not gok, "consume must reject backends without lock lifecycle")
assert(gout:find("lock consumption supports arch and deb only", 1, true), gout)

-- drift: config requests a name the lock lacks
local add_lock = { schema_version = 1, kind = "kodos-lock", distro = "arch",
                   requested = {}, packages = {} }
local dropname = anames[#anames]
for _, nm in ipairs(anames) do
    if nm ~= dropname then
        add_lock.requested[#add_lock.requested + 1] = nm
        add_lock.packages[nm] = { version = "1.0-r0", checksum = "abc" }
    end
end
write_json103("_scratch_lock103.json", add_lock)
local dout, dok = lockrun("7", "--consume", "_scratch_lock103.json", "--", ESZ, "_scratch_arch103.lua")
assert(not dok, "add drift must abort")
assert(dout:find("config requests " .. dropname .. " but the lock has no entry", 1, true), dout)

-- drift: lock carries a name the config no longer requests
local rem_lock = { schema_version = 1, kind = "kodos-lock", distro = "arch",
                   requested = {}, packages = {} }
for _, nm in ipairs(anames) do
    rem_lock.requested[#rem_lock.requested + 1] = nm
    rem_lock.packages[nm] = { version = "1.0-r0", checksum = "abc" }
end
rem_lock.requested[#rem_lock.requested + 1] = "bogus-extra-pkg"
rem_lock.packages["bogus-extra-pkg"] = { version = "1.0-r0", checksum = "abc" }
write_json103("_scratch_lock103.json", rem_lock)
local rout, rok = lockrun("7", "--consume", "_scratch_lock103.json", "--", ESZ, "_scratch_arch103.lua")
assert(not rok, "remove drift must abort")
assert(rout:find("config no longer requests bogus-extra-pkg", 1, true), rout)

-- drift: config version pin disagrees with the lock
write_json103("_scratch_lock103.json", base_lock)
local f_pin103 = assert(io.open("_scratch_pin103.lua", "w"))
f_pin103:write('return { packages = { { repo = "base", name = "base", version = "9.9-r9" } } }')
f_pin103:close()
local pout, pok = lockrun("7", "--consume", "_scratch_lock103.json", "--", ESZ, "_scratch_arch103.lua", "_scratch_pin103.lua")
assert(not pok, "pin mismatch must abort")
assert(pout:find("lock pins base=1.0-r0 but config pins base=9.9-r9", 1, true), pout)

-- malformed locks fail closed
for _, bad in ipairs({
    { schema_version = 2, kind = "kodos-lock", distro = "arch" },
    { schema_version = 1, kind = "kodos-generation", distro = "arch" },
    { schema_version = 1, kind = "kodos-lock", distro = "alpine" },
}) do
    write_json103("_scratch_lock103.json", bad)
    local bout, bok = lockrun("7", "--consume", "_scratch_lock103.json", "--", ESZ, "_scratch_arch103.lua")
    assert(not bok, "malformed lock must abort: " .. jsonl.encode(bad))
    assert(bout:find("malformed lockfile", 1, true), bout)
end

-- ====== #12 PR 2: deb joins the lifecycle ======
local f_deb = assert(io.open("_scratch_deb103.lua", "w"))
f_deb:write('return { repos = { base = { type = "deb", mirror = "http://mirror.invalid", suite = "trixie" } } }')
f_deb:close()

-- install-set: the deb config passes the gate; backend sets are in the output
local dout, dok = lockrun("--install-set", "--", ESZ, "_scratch_deb103.lua")
assert(dok, "install-set (deb layer) failed: " .. dout)
local dnames = jsonl.decode(dout).requested
local dseen = {}
for _, nm in ipairs(dnames) do dseen[nm] = true end
for _, want in ipairs({ "apt", "base-files", "dash", "systemd", "systemd-sysv",
                        "tzdata", "linux-image-amd64", "firmware-linux",
                        "grub-efi-amd64", "efibootmgr" }) do
    assert(dseen[want], "install-set missing deb set member " .. want)
end

-- consume: lock echoed verbatim (filename rides through), kernel stamped,
-- deterministic
local dpkgs = {}
for _, nm in ipairs(dnames) do
    dpkgs[nm] = { version = "1.0", checksum = "abc",
                  filename = "pool/main/x/" .. nm .. "_1.0_amd64.deb" }
end
write_json103("_scratch_lock_deb103.json",
              { schema_version = 1, kind = "kodos-lock", distro = "deb",
                requested = dnames, packages = dpkgs })
local g1, g1ok = lockrun("7", "--consume", "_scratch_lock_deb103.json", "--", ESZ, "_scratch_deb103.lua")
assert(g1ok, "deb consume happy path failed: " .. g1)
local dgen = jsonl.decode(g1)
assert(dgen.distro == "deb", "consume output distro")
-- eszkoz declares no kernel variant (default); deb's default kernel set
-- leads with linux-image-amd64, stamped from the lock's version
assert(dgen.kernel == "linux-image-amd64-1.0", "kernel stamp: " .. tostring(dgen.kernel))
for nm, pin in pairs(dpkgs) do
    local got = dgen.packages[nm]
    assert(got and got.version == pin.version and got.checksum == pin.checksum
               and got.filename == pin.filename, "verbatim pin " .. nm)
end
local g2out, _ = lockrun("7", "--consume", "_scratch_lock_deb103.json", "--", ESZ, "_scratch_deb103.lua")
assert(g1 == g2out, "consume output not deterministic")

-- wrong distro on a deb host: fail closed, never consumed
write_json103("_scratch_lock_debal103.json",
              { schema_version = 1, kind = "kodos-lock", distro = "alpine",
                requested = {}, packages = {} })
local w1, w1ok = lockrun("7", "--consume", "_scratch_lock_debal103.json", "--", ESZ, "_scratch_deb103.lua")
assert(not w1ok, "consume must reject an alpine lock on a deb host")
assert(w1:find("malformed lockfile: distro alpine (host is deb)", 1, true), w1)

-- drift: the lock lacks a name the config requests (fails closed)
local dropname = dnames[#dnames]
local ddrop = {}
for nm, pin in pairs(dpkgs) do if nm ~= dropname then ddrop[nm] = pin end end
write_json103("_scratch_lock_debdrop103.json",
              { schema_version = 1, kind = "kodos-lock", distro = "deb",
                requested = dnames, packages = ddrop })
local dr1, dr1ok = lockrun("7", "--consume", "_scratch_lock_debdrop103.json", "--", ESZ, "_scratch_deb103.lua")
assert(not dr1ok, "drift must fail closed")
assert(dr1:find("config requests " .. dropname, 1, true)
           and dr1:find("but the lock has no entry", 1, true), dr1)

os.remove("_scratch_arch103.lua")
os.remove("_scratch_deb103.lua")
os.remove("_scratch_pin103.lua")
os.remove("_scratch_lock103.json")
os.remove("_scratch_lock_al.json")
os.remove("_scratch_lock_deb103.json")
os.remove("_scratch_lock_debal103.json")
os.remove("_scratch_lock_debdrop103.json")
print("PASS: lock lifecycle (install-set + consume + drift gates, arch+deb)")
