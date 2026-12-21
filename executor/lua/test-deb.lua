-- test-deb.lua — debindex.lua (deb backend): dpkg version comparison,
-- Packages stanza parse, dependency-clause parse, closure resolution.
-- Hermetic: synthetic fixtures inline (no real-index dependency, unlike
-- test-lock.lua). Run: KODOS_INPROCESS=1 ../kodos-exec lua test-deb.lua

local debindex = require("debindex")

-- ====== 1. dpkg version comparison ======
-- Algorithm = dpkg version.c order() semantics (Debian policy §5.6.12,
-- verified against dpkg 1.23.7 lib/dpkg/version.c): '~' sorts below
-- everything including end-of-string; end-of-string sorts below everything
-- except '~'; digit runs compare numerically (leading zeros ignored);
-- letters sort by ASCII and BEFORE all non-letters — order() gives other
-- characters code+256 (digits the 0 sentinel when met outside a digit
-- run). Epoch splits first, then upstream and revision are compared
-- separately.
local vcases = {
    { "1.0~rc1", "1.0", -1 },        -- '~' below end-of-string
    { "1.0", "1.0~rc1", 1 },         -- mirror
    { "1.0~alpha", "1.0~beta", -1 }, -- letters by codepoint
    { "1.0", "1.0a", -1 },           -- letter above end-of-string
    { "1.0~rc2", "1.0~rc11", -1 },   -- digit runs numeric
    { "1.0~rc11", "1.0~rc2", 1 },
    { "2:1.0", "1:99", 1 },          -- epoch dominates
    { "0:1.0", "1.0", 0 },           -- explicit epoch 0 == implicit
    { "1:2.39", "1:2.39-1", -1 },    -- empty revision below "1"
    { "1.0-1", "1.0-2", -1 },
    { "1.0", "1.0", 0 },
    { "1.01", "1.1", 0 },            -- leading zeros ignored in digit runs
    -- order() classes the codepoint comparison got backwards:
    { "1.0a", "1.0+1", -1 },         -- letters sort before ALL non-letters
    { "1.0", "1.0+1", -1 },          -- '+' suffix newer than end-of-string
    { "x.a", "x.+", -1 },            -- letter below punctuation (code+256)
    { "1.2", "1.+", -1 },            -- digit sentinel below punctuation
    { "a1", "ab", -1 },              -- digit sentinel below letters
    { "0+git.20220712-55bad92-1", "0+git2016.11.26-3", 1 }, -- fuzz pair
}
for _, c in ipairs(vcases) do
    local got = debindex.compare(c[1], c[2])
    assert(got == c[3], c[1] .. " vs " .. c[2] .. ": want " .. c[3] .. ", got " .. got)
end

-- ====== 2. stanza + dependency-clause parse ======
local STANZA = [[
Package: app
Version: 1.0
Filename: pool/main/a/app/app_1.0_amd64.deb
SHA256: abc123
Depends: libc6 (>= 2.31), libgcc-s1 (>= 4.2) | libgcc1
Pre-Depends: perl:any
Provides: virtpkg (= 2.0), plainvirt
Conflicts: badpkg
Breaks: oldpkg (<< 3)
Description: synthetic test package
]]

local idx = debindex.parse(STANZA)
local rec = idx.app
assert(rec, "parse: app stanza present")
assert(rec.name == "app", "parse: rec carries its name")
assert(rec.version == "1.0", "parse: version")
assert(rec.checksum == "abc123", "parse: SHA256 -> checksum")
assert(rec.filename == "pool/main/a/app/app_1.0_amd64.deb", "parse: filename")

-- depends: AND of OR-groups. "a (>= 1), b | c" => [ {a>=1} ], [ {b}, {c} ]
assert(#rec.depends == 2, "depends: two AND groups")
assert(#rec.depends[1] == 1 and rec.depends[1][1].name == "libc6", "group 1")
assert(#rec.depends[1][1].ops == 1
    and rec.depends[1][1].ops[1].op == ">="
    and rec.depends[1][1].ops[1].ver == "2.31", "libc6 constraint")
assert(#rec.depends[2] == 2, "group 2 has two alternatives")
assert(rec.depends[2][1].name == "libgcc-s1"
    and rec.depends[2][1].ops[1].op == ">="
    and rec.depends[2][1].ops[1].ver == "4.2", "first alternative")
assert(rec.depends[2][2].name == "libgcc1"
    and #rec.depends[2][2].ops == 0, "second alternative, unversioned")

-- arch qualifier stripped from the name
assert(#rec.pre_depends == 1 and rec.pre_depends[1][1].name == "perl",
    "pre-depends: :any qualifier stripped")

-- provides: bare or versioned, same clause shape
local function find_provides(r, n)
    for _, g in ipairs(r.provides) do
        for _, alt in ipairs(g) do
            if alt.name == n then return alt end
        end
    end
end
assert(find_provides(rec, "virtpkg").ops[1].op == "="
    and find_provides(rec, "virtpkg").ops[1].ver == "2.0", "versioned provides")
assert(#find_provides(rec, "plainvirt").ops == 0, "bare provides")

-- tilde survives inside a version constraint
local tidx = debindex.parse(
    "Package: t\nVersion: 1\nFilename: pool/t/t_1_amd64.deb\nSHA256: d\n"
    .. "Depends: init-system-helpers (>= 1.54~)\n")
local talt = tidx.t.depends[1][1]
assert(talt.name == "init-system-helpers" and talt.ops[1].ver == "1.54~",
    "tilde inside constraint")

-- ====== 3. format detection ======
assert(debindex.is_deb_packages(STANZA), "detect: 'Package: ' on line 1")
assert(debindex.is_deb_packages("Origin: X\n\nPackage: x\nFilename: y\n"),
    "detect: header lines before first stanza")
assert(not debindex.is_deb_packages("P:foo\nV:1.0\nF:foo.apk\n"),
    "detect: apk index text is not deb")
assert(not debindex.is_deb_packages("%NAME%:foo\n%VERSION%:1.0\n"),
    "detect: alpm desc text is not deb")

-- ====== 4. closure ======
local function stanza(name, ver, fn, sha, extra)
    local s = "Package: " .. name .. "\nVersion: " .. ver
        .. "\nFilename: " .. fn .. "\nSHA256: " .. sha
    if extra then s = s .. "\n" .. extra end
    return s .. "\n\n"
end

local CT = ""
    .. stanza("ktest-base", "1.0", "pool/main/k/ktest-base/ktest-base_1.0_amd64.deb",
        "sha-base", "Depends: ktest-dep (>= 0.5)")
    .. stanza("ktest-dep", "0.5", "pool/main/k/ktest-dep/ktest-dep_0.5_amd64.deb", "sha-dep")
    .. stanza("provider", "2.0", "pool/main/p/provider/provider_2.0_amd64.deb",
        "sha-provider", "Provides: virtpkg (= 2.0)")
    .. stanza("altapp", "1.0", "pool/main/a/altapp/altapp_1.0_amd64.deb",
        "sha-altapp", "Depends: bbb | aaa")
    .. stanza("aaa", "1.0", "pool/main/a/aaa/aaa_1.0_amd64.deb", "sha-aaa")
    .. stanza("bbb", "1.0", "pool/main/b/bbb/bbb_1.0_amd64.deb", "sha-bbb")
    .. stanza("vapp", "1.0", "pool/main/v/vapp/vapp_1.0_amd64.deb",
        "sha-vapp", "Depends: virtpkg (>= 1.9)")
    .. stanza("bareprov", "1.0", "pool/main/b/bareprov/bareprov_1.0_amd64.deb",
        "sha-bareprov", "Provides: barevirt")
    .. stanza("vapp2", "1.0", "pool/main/v/vapp2/vapp2_1.0_amd64.deb",
        "sha-vapp2", "Depends: barevirt (>= 1)")
    .. stanza("failapp", "1.0", "pool/main/f/failapp/failapp_1.0_amd64.deb",
        "sha-failapp", "Depends: ktest-dep (>= 9.9)")
    .. stanza("confapp", "1.0", "pool/main/c/confapp/confapp_1.0_amd64.deb",
        "sha-confapp", "Conflicts: ktest-dep")
    .. stanza("breakapp", "1.0", "pool/main/b/breakapp/breakapp_1.0_amd64.deb",
        "sha-breakapp", "Breaks: ktest-dep")
    -- versioned Breaks, both outcomes (real shape: trixie libapt-pkg7.0
    -- Breaks: apt (<< 1.6~) — apt 3.0.4 satisfies none of it, no conflict)
    .. stanza("breakver", "1.0", "pool/main/b/breakver/breakver_1.0_amd64.deb",
        "sha-breakver", "Breaks: ktest-dep (<< 0.1)")
    .. stanza("breaksat", "1.0", "pool/main/b/breaksat/breaksat_1.0_amd64.deb",
        "sha-breaksat", "Breaks: ktest-dep (>> 0.1)")
    .. stanza("foo", "1.0", "pool/main/f/foo/foo_1.0_amd64.deb", "sha-foo")
    .. stanza("foov", "1.0", "pool/main/f/foov/foov_1.0_amd64.deb",
        "sha-foov", "Provides: foo (= 2.0)")
    .. stanza("realapp", "1.0", "pool/main/r/realapp/realapp_1.0_amd64.deb",
        "sha-realapp", "Depends: foo")
    -- operator table (policy §7.1): <= at-or-below, legacy > at-or-above.
    -- ktest-dep is 0.5: satisfies <= 0.5 (boundary) and > 0.1, violates
    -- <= 0.4 and > 0.6.
    .. stanza("lteapp", "1.0", "pool/l/lteapp/lteapp_1.0_amd64.deb", "sha-lteapp",
        "Depends: ktest-dep (<= 0.5)")
    .. stanza("gtapp", "1.0", "pool/g/gtapp/gtapp_1.0_amd64.deb", "sha-gtapp",
        "Depends: ktest-dep (> 0.1)")
    .. stanza("ltefail", "1.0", "pool/l/ltefail/ltefail_1.0_amd64.deb", "sha-ltefail",
        "Depends: ktest-dep (<= 0.4)")
    .. stanza("gtfail", "1.0", "pool/g/gtfail/gtfail_1.0_amd64.deb", "sha-gtfail",
        "Depends: ktest-dep (> 0.6)")
    -- conflicts/breaks through Provides (policy §7.5): an unversioned clause
    -- fires against any provider; a versioned clause fires only against a
    -- versioned provides entry satisfying it; a bare provides never violates
    -- a versioned clause. §7.4: conflicting with a virtual you provide is
    -- not a conflict.
    .. stanza("cf-virt", "1.0", "pool/c/cf-virt/cf-virt_1.0_amd64.deb", "sha-cfvirt",
        "Conflicts: virtfacility")
    .. stanza("vp-ver", "1.0", "pool/v/vp-ver/vp-ver_1.0_amd64.deb", "sha-vpver",
        "Provides: virtfacility (= 1.0)")
    .. stanza("cf-lo", "1.0", "pool/c/cf-lo/cf-lo_1.0_amd64.deb", "sha-cflo",
        "Conflicts: lowver (<< 0.5)")
    .. stanza("vp-hi", "1.0", "pool/v/vp-hi/vp-hi_1.0_amd64.deb", "sha-vphi",
        "Provides: lowver (= 1.0)")
    .. stanza("cf-bare", "1.0", "pool/c/cf-bare/cf-bare_1.0_amd64.deb", "sha-cfbare",
        "Conflicts: barething (>> 0.1)")
    .. stanza("bp-bare", "1.0", "pool/b/bp-bare/bp-bare_1.0_amd64.deb", "sha-bpbare",
        "Provides: barething")
    .. stanza("selfvirt", "1.0", "pool/s/selfvirt/selfvirt_1.0_amd64.deb", "sha-selfvirt",
        "Provides: selfthing\nConflicts: selfthing")
    .. stanza("cf-ge", "1.0", "pool/c/cf-ge/cf-ge_1.0_amd64.deb", "sha-cfge",
        "Conflicts: hitver (>= 1.0)")
    .. stanza("vp-hit", "1.0", "pool/v/vp-hit/vp-hit_1.0_amd64.deb", "sha-vphit",
        "Provides: hitver (= 2.0)")

local cidx = debindex.parse(CT)

-- 4.1 real request: lock carries the index's version/checksum/filename;
--     the closure pulls the Depends edge
local locked = debindex.closure({ "ktest-base" }, cidx)
assert(locked["ktest-base"], "real request locked")
assert(locked["ktest-base"].version == "1.0"
    and locked["ktest-base"].checksum == "sha-base"
    and locked["ktest-base"].filename == "pool/main/k/ktest-base/ktest-base_1.0_amd64.deb",
    "locked entry carries index fields")
assert(locked["ktest-dep"], "closure pulled Depends")

-- 4.2 virtual request resolves to the providing real package
local locked2 = debindex.closure({ "virtpkg" }, cidx)
assert(locked2["provider"], "virtual request -> provider")
assert(locked2["virtpkg"] == nil, "virtual name is not a lock key")

-- 4.3 versioned dep on a virtual name: satisfied by versioned provides
assert(debindex.closure({ "vapp" }, cidx)["provider"],
    "versioned virtual dep satisfied by provides (= 2.0) >= 1.9")

-- 4.4 versioned dep on a BARE provides cannot be satisfied -> loud error
local ok4, err4 = pcall(debindex.closure, { "vapp2" }, cidx)
assert(not ok4 and tostring(err4):find("barevirt", 1, true),
    "bare provides cannot satisfy versioned dep: " .. tostring(err4))

-- 4.5 alternatives pick the sorted-first satisfiable candidate
local locked5 = debindex.closure({ "altapp" }, cidx)
assert(locked5["aaa"] and not locked5["bbb"], "alternatives pick sorted-first")

-- 4.6 versioned dep on a real package fails -> error names the dep
local ok6, err6 = pcall(debindex.closure, { "failapp" }, cidx)
assert(not ok6 and tostring(err6):find("ktest-dep", 1, true),
    "unsatisfied versioned dep: " .. tostring(err6))

-- 4.7 requested name absent from index and provides -> error names it
local ok7, err7 = pcall(debindex.closure, { "nosuchpkg" }, cidx)
assert(not ok7 and tostring(err7):find("nosuchpkg", 1, true),
    "missing request: " .. tostring(err7))

-- 4.8 Conflicts/Breaks pair -> error names both
local ok8, err8 = pcall(debindex.closure, { "confapp", "ktest-dep" }, cidx)
assert(not ok8 and tostring(err8):find("confapp", 1, true)
    and tostring(err8):find("ktest-dep", 1, true), "conflict: " .. tostring(err8))
local ok9, err9 = pcall(debindex.closure, { "breakapp", "ktest-dep" }, cidx)
assert(not ok9 and tostring(err9):find("breakapp", 1, true)
    and tostring(err9):find("ktest-dep", 1, true), "breaks: " .. tostring(err9))

-- 4.8b versioned Breaks: the constraint is judged against the ALREADY-
-- LOCKED package's version (the reverse direction). breakver breaks
-- ktest-dep (<< 0.1); ktest-dep 0.5 satisfies none of it -> co-installable
-- in both lock orders (real shape: trixie libapt-pkg7.0 Breaks: apt << 1.6~
-- vs apt 3.0.4). breaksat breaks ktest-dep (>> 0.1); 0.5 satisfies -> loud
-- error in both orders.
local ok8b, err8b = pcall(debindex.closure, { "ktest-dep", "breakver" }, cidx)
assert(ok8b, "unsatisfied versioned break must not error: " .. tostring(err8b))
assert(debindex.closure({ "breakver", "ktest-dep" }, cidx)["breakver"],
    "unsatisfied versioned break, mirror order")
local ok8c, err8c = pcall(debindex.closure, { "ktest-dep", "breaksat" }, cidx)
assert(not ok8c and tostring(err8c):find("breaksat", 1, true)
    and tostring(err8c):find("ktest-dep", 1, true),
    "satisfied versioned break must error: " .. tostring(err8c))
assert(not pcall(debindex.closure, { "breaksat", "ktest-dep" }, cidx),
    "satisfied versioned break, mirror order")

-- 4.9 real package beats a provides of the same name
local locked10 = debindex.closure({ "realapp" }, cidx)
assert(locked10["foo"] and not locked10["foov"], "real beats provides")

-- 4.10 <= is at-or-below per policy §7.1 (ktest-dep 0.5 satisfies <= 0.5)
assert(debindex.closure({ "lteapp" }, cidx)["ktest-dep"], "<= boundary satisfies")
-- 4.11 legacy > is accepted: 0.5 is at-or-above 0.1
assert(debindex.closure({ "gtapp" }, cidx)["ktest-dep"], "legacy > satisfied")
-- 4.12 <= still constrains: 0.5 violates <= 0.4 -> loud error naming the dep
local okLTE, errLTE = pcall(debindex.closure, { "ltefail" }, cidx)
assert(not okLTE and tostring(errLTE):find("ktest-dep", 1, true),
    "<= violated: " .. tostring(errLTE))
-- 4.13 legacy > still constrains: 0.5 is NOT at-or-above 0.6 -> loud error
local okGT, errGT = pcall(debindex.closure, { "gtfail" }, cidx)
assert(not okGT and tostring(errGT):find("ktest-dep", 1, true),
    "> violated: " .. tostring(errGT))

-- 4.14 unversioned Conflicts fires against a versioned provides — both
-- orders, error naming the two REAL packages
local function clashErr(a, b)
    local ok1, e1 = pcall(debindex.closure, { a, b }, cidx)
    local ok2, e2 = pcall(debindex.closure, { b, a }, cidx)
    assert(not ok1 and tostring(e1):find(a, 1, true) and tostring(e1):find(b, 1, true),
        a .. " x " .. b .. " order 1: " .. tostring(e1))
    assert(not ok2 and tostring(e2):find(a, 1, true) and tostring(e2):find(b, 1, true),
        a .. " x " .. b .. " order 2: " .. tostring(e2))
end
clashErr("cf-virt", "vp-ver")
-- 4.15 versioned clause, providing version doesn't satisfy -> co-installable
assert(debindex.closure({ "cf-lo", "vp-hi" }, cidx)["cf-lo"], "non-matching provides version")
-- 4.16 bare provides + versioned clause -> NO fire (policy §7.5)
assert(debindex.closure({ "cf-bare", "bp-bare" }, cidx)["cf-bare"], "bare provides vs versioned clause")
-- 4.17 §7.4 self/virtual exception: conflicting with a virtual you provide
assert(debindex.closure({ "selfvirt" }, cidx)["selfvirt"], "self virtual exception")
-- 4.18 versioned clause satisfied by the providing version -> fires
clashErr("cf-ge", "vp-hit")

-- ====== 5. integration: lockfile.lua main mode against a synthetic deb
-- index. Scratch files live in cwd (same convention as test-lock.lua);
-- -noboot keeps the requested set to the config's own packages.
local function scratch(name, body)
    local f = assert(io.open(name, "w"))
    f:write(body)
    f:close()
    return name
end

local PKGS = table.concat({
    "Package: ktest-app",
    "Version: 1.0",
    "Filename: pool/main/k/ktest-app/ktest-app_1.0_amd64.deb",
    "SHA256: sha-app",
    "Depends: ktest-dep (>= 0.5)",
    "",
    "Package: ktest-dep",
    "Version: 0.5",
    "Filename: pool/main/k/ktest-dep/ktest-dep_0.5_amd64.deb",
    "SHA256: sha-dep",
    "",
}, "\n")

local idx_path = scratch("_scratch_deb_pkgs", PKGS)
-- full schema shape (validate runs in lockfile main mode); -noboot keeps
-- the requested set to the config's own packages
local cfg_path = scratch("_scratch_deb_conf.lua", [[
return {
    repos = { base = { type = "deb", mirror = "http://mirror.invalid", suite = "trixie" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "debtest", locale = { default = "C.UTF-8" } },
    generations = { storage = "store", root = "/kod" },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    packages = { { repo = "base", name = "ktest-app" } },
}
]])

local function run_lock(cfgfile)
    local args = { "0", "-noboot", idx_path, "--", cfgfile }
    if os.getenv("KODOS_INPROCESS") == "1" then
        return kodos_run("lockfile.lua", unpack(args))
    end
    local h = assert(io.popen((os.getenv("KODOS_LUA_CMD") or "lua")
        .. " lockfile.lua " .. table.concat(args, " ") .. " 2>/dev/null"))
    local out = h:read("*a")
    h:close()
    return out
end

local out = run_lock(cfg_path)
assert(out:find('"kind": "kodos-generation"', 1, true), "generation kind")
assert(out:find('"distro": "deb"', 1, true), "distro must be deb")
assert(out:find('"filename": "pool/main/k/ktest-app/ktest-app_1.0_amd64.deb"', 1, true),
       "requested entry must carry its Filename pin")
assert(out:find('"checksum": "sha-app"', 1, true),
       "requested entry must carry the index checksum")
assert(out:find('"ktest-dep": {', 1, true), "closure ran: dependency locked")

-- determinism: same index -> byte-identical generation
assert(out == run_lock(cfg_path), "deb generation output is not deterministic")

-- pin drift: the index carries a version the config's pin disagrees with
-- -> loud error, mirroring arch
local cfg_pin = scratch("_scratch_deb_pin.lua", [[
return {
    repos = { base = { type = "deb", mirror = "http://mirror.invalid", suite = "trixie" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "debtest", locale = { default = "C.UTF-8" } },
    generations = { storage = "store", root = "/kod" },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    packages = { { repo = "base", name = "ktest-app", version = "9.9" } },
}
]])
local okpin, e
if os.getenv("KODOS_INPROCESS") == "1" then
    okpin, e = pcall(kodos_run, "lockfile.lua", "0", "-noboot", idx_path, "--", cfg_pin)
else
    local h = assert(io.popen((os.getenv("KODOS_LUA_CMD") or "lua")
        .. " lockfile.lua 0 -noboot " .. idx_path .. " -- " .. cfg_pin .. " 2>&1"))
    e = h:read("*a")
    h:close()
    okpin = false
end
assert(not okpin, "a pin the index disagrees with must abort the lock")
assert(tostring(e):find("ktest-app", 1, true), "pin-drift error must name the package")

os.remove(idx_path)
os.remove(cfg_path)
os.remove(cfg_pin)

print("test-deb: ok")
