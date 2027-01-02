-- test-generate.lua — pin the IR contract: run generate.lua (base and
-- layered) and assert shape, order, and layering effects. Run: lua test-generate.lua
local function run(...)
    if os.getenv("KODOS_INPROCESS") == "1" then
        -- Each vararg may be a space-joined string (matches host-popen style);
        -- split all args on spaces to get individual script arguments.
        local args = {}
        for _, s in ipairs({ ... }) do
            for w in s:gmatch("%S+") do args[#args + 1] = w end
        end
        return kodos_run("generate.lua", unpack(args)) -- Lua 5.1: table.unpack is just unpack
    end
    local cmd = (os.getenv("KODOS_LUA_CMD") or "lua") .. " generate.lua "
                .. table.concat({ ... }, " ") .. " 2>/dev/null"
    local h = assert(io.popen(cmd))
    local out = h:read("*a")
    h:close()
    assert(#out > 100, "generator produced no output")
    return out
end

local function pos(out, s)
    local p = out:find(s, 1, true)
    assert(p, "missing from IR: " .. s)
    return p
end

-- ====== base only: everything the config states directly ======
local base = run("../../example/eszkoz/system.lua")
assert(pos(base, '"unit": "cupsd"') > 0,
       "printing enabled in base config")
assert(pos(base, '"timeout": 10') > 0, "base bootloader timeout")
assert(pos(base, '"shell": "/bin/bash"') > 0, "base abuss shell")

-- /tmp is shared session state, not generation content: mount it as tmpfs
-- before activation so activateGeneration's mountpoint skip leaves the live
-- /tmp alone (no symlink into /kod/generation/current), and fstab remounts
-- it on every boot (fresh, 1777).
assert(base:find('tmpfs\\t/tmp\\ttmpfs\\t', 1, true),
       "fstab must mount shared /tmp as tmpfs")
assert(pos(base, '"partition": "tmpfs"') < pos(base, '"op": "create_generation"'),
       "tmpfs /tmp must be mounted before generation activation")

-- #95: remote filesystems are fstab-only, with network ordering + no-fail
-- semantics. They must not become runtime mount actions during apply.
local f_nm = assert(io.open("_scratch_network_mounts.lua", "w"))
f_nm:write([[
return { storage = { mounts = {
    { source = "server:/exports/archive", type = "nfs",
      mountpoint = "/mnt/archive", options = "ro,_netdev,nofail,vers=4,_netdev" },
    { source = "//files/share", type = "cifs",
      mountpoint = "/mnt/share" },
} } }
]])
f_nm:close()
local nm = run("../../example/eszkoz/system.lua _scratch_network_mounts.lua")
local nfs_line = 'server:/exports/archive\\t/mnt/archive\\tnfs\\tro,_netdev,nofail,vers=4\\t0\\t0'
local cifs_line = '//files/share\\t/mnt/share\\tcifs\\tdefaults,_netdev,nofail\\t0\\t0'
assert(pos(nm, nfs_line) > 0, "nfs fstab line missing or unsafe options")
assert(pos(nm, cifs_line) > 0, "cifs fstab line missing or unsafe options")
assert(pos(nm, nfs_line) < pos(nm, cifs_line), "network fstab lines must sort by mountpoint")
assert(not nm:find('"partition": "server:/exports/archive"', 1, true),
       "nfs source must not become a runtime mount action")
assert(not nm:find('"partition": "//files/share"', 1, true),
       "cifs source must not become a runtime mount action")
os.remove("_scratch_network_mounts.lua")

-- ====== layered: machine + user overlays change exactly what they say ======
local out = run("../../example/eszkoz/system.lua ../../example/eszkoz/layers/machine.lua ../../example/eszkoz/layers/user.lua")

-- backend resolution happened (distro names, not canonical)
assert(pos(out, '"clang20"') and not out:find("clang19", 1, true))
assert(pos(out, '"linux-lts"') and pos(out, '"musl-locales"'))
assert(pos(out, '"mirror": "https://dl-cdn.alpinelinux.org/alpine/v3.24"'))

-- layering effects reached the IR
assert(not out:find("cups", 1, true), "printing disabled by machine layer must"
       .. " vanish from packages AND actions")
assert(pos(out, '"timeout": 3') > 0, "machine layer timeout override")
assert(pos(out, '"shell": "/bin/bash"') > 0, "machine layer shell override")
assert(not out:find("/usr/bin/zsh", 1, true), "the retired zsh default must"
       .. " never reach the IR")
-- user-environment packages (layers/user.lua lands them in
-- users.abuss.environment) are the user store's material: NOT in the system IR
assert(not out:find('"bat"', 1, true),
       "user-layer environment package must stay out of the system IR")
assert(pos(out, '"dust"') > 0, "system package (cli_tools dust) stays in the IR")
assert(pos(out, '"tlp"') and pos(out, '"unit": "tlp"'),
       "layer-introduced escape-hatch service enabled")
assert(pos(out, '"quiet"'), "machine layer kernel argument appended")

-- service rules from the backend registry
assert(pos(out, '"unit": "sshd"') and pos(out, '"runlevel": "boot"'))
assert(pos(out, '"settings_file": "/etc/ssh/sshd_config"'))
assert(pos(out, '"permit_root_login": false'))
do -- #100: configure_service carries the owning package for baseline lookup.
  -- Keys are sorted (name < packages < settings_file), so packages must sit
  -- between the LAST "name" before settings_file and settings_file itself —
  -- a later action's packages must not satisfy the pin.
  local sfi = assert(out:find('"settings_file": "/etc/ssh/sshd_config"', 1, true))
  local _, nameEnd = assert(out:sub(1, sfi):find('.*"name": "ssh"'))
  local p = out:find('"packages":', nameEnd, true)
  local o = p and out:find('"openssh"', p, true)
  assert(p and p < sfi and o and o < sfi,
         "configure_service sshd action carries packages=[openssh]")
end
assert(pos(out, '"unit": "tailscale"'), "escape hatch unit = service key")
assert(not out:find('"unit": "pipewire', 1, true),
       "backend service_name=false means packages only, never enabled")
assert(pos(out, '"pipewire-jack"') and pos(out, '"wireplumber"'),
       "backend baseline + additive config packages both installed")

-- storage plan must carry sizes: the executor cannot partition from names alone
assert(pos(out, '"size": "512MB"') and pos(out, '"type": "esp"')
       and pos(out, '"size": "100%"'),
       "partition_disk must carry index/name/size/type per partition")

-- destroying a partition table is bootstrap-only: the installers inject the
-- wipe field into their own actions.json, and a generated stream (kodos apply
-- included) must never be able to carry it.
assert(not out:find('"wipe"', 1, true),
    "generated streams must never carry the wipe field")

-- home layer
assert(pos(out, '"op": "enable_home_service"')
       and pos(out, '"mechanism": "user-daemon"')
       and pos(out, '"user": "abuss"'))

-- networking (machine layer material): profiles emitted as an ordered,
-- settings-free action; psk travels ONLY as a secret reference
assert(pos(out, '"op": "configure_network"') > pos(out, '"op": "install_packages"')
       and pos(out, '"op": "configure_network"') < pos(out, '"op": "create_generation"'),
       "configure_network must sit between install and generation")
assert(pos(out, '"ssid": "homecloud"'))
assert(pos(out, '"secret": "wifi.home.psk"'), "psk travels as secret reference")
assert(not out:find('"psk": "', 1, true), "raw psk value is inexpressible")
local cs_count = 0
for _ in out:gmatch('"op": "configure_service"') do cs_count = cs_count + 1 end
assert(cs_count == 1, "only ssh gets configure_service; connections are not settings")

-- canonical ordering (IR.md): storage -> repos (ON the mounted root: the
-- repo tree + repos.d must survive the root mount) -> files -> install
-- -> generation -> activate -> users/services (they run INSIDE the
-- activated chroot) -> bootloader
local order = {
    '"op": "partition_disk"', '"op": "format"', '"op": "create_swap"',
    '"op": "mount"', '"op": "configure_repos"', '"op": "write_file"',
    '"op": "install_packages"', '"op": "create_generation"',
    '"op": "activate_generation"', '"op": "create_user"',
    '"op": "enable_service"', '"op": "install_bootloader"',
}
local last = 0
for _, s in ipairs(order) do
    local p = pos(out, s)
    assert(p > last, "out of order: " .. s)
    last = p
end

-- determinism: two runs byte-identical
local again = run("../../example/eszkoz/system.lua ../../example/eszkoz/layers/machine.lua ../../example/eszkoz/layers/user.lua")
assert(out == again, "generator output is not deterministic")

-- flatpak: repos.flatpak + {repo="flatpak"} tags -> backend tool package,
-- remote config, and system + per-user install actions (scratch layer)
local f2 = assert(io.open("_scratch_flatpak.lua", "w"))
f2:write([[
return {
    repos = { flatpak = { type = "flatpak", name = "flathub",
        url = "https://dl.flathub.org/repo/flathub.flatpakrepo" } },
    packages = { { repo = "flatpak", name = "org.gimp.GIMP" } },
    users = { abuss = { environment = { packages = {
        { repo = "flatpak", name = "com.spotify.Client" } } } } },
}
]])
f2:close()
local fp = run("../../example/eszkoz/system.lua", "_scratch_flatpak.lua")
assert(pos(fp, '"flatpak"') < pos(fp, '"op": "install_packages"'),
       "backend flatpak tool package must be in the install set")
assert(pos(fp, '"op": "install_packages"') < pos(fp, '"op": "configure_flatpak_remote"'),
       "remote is configured only after the tool exists")
assert(pos(fp, '"name": "flathub"') and pos(fp, "flathub.flatpakrepo"))
local s1, s2 = fp:find('"op": "install_flatpak"'), nil
s2 = fp:find('"op": "install_flatpak"', s1 + 1)
assert(s1 and s2, "system + per-user install_flatpak actions expected")
assert(pos(fp, '"org.gimp.GIMP"') > pos(fp, '"op": "install_packages"'),
       "system app installed after the tool")
assert(pos(fp, '"com.spotify.Client"') > pos(fp, '"org.gimp.GIMP"'),
       "user app action comes after the system one")
assert(fp:find('"user": "abuss"', s2), "per-user scope carries the login")
assert(not fp:sub(1, pos(fp, '"op": "install_packages"')):find("gimp", 1, true),
       "app ids must never enter the distro install set")
os.remove("_scratch_flatpak.lua")

-- ====== user environments are NOT system closure (#): packages declared
-- in users.*.environment belong to kodos user apply's own store; the system
-- install set carries only what the config states outside users (the login
-- shell's package must therefore be listed in system packages). ======
local f_ue = assert(io.open("_scratch_userenv.lua", "w"))
f_ue:write([[
return {
    repos = { base = { type = "apk",
        mirror = "https://dl-cdn.alpinelinux.org/alpine/v3.24" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "ue", timezone = "UTC",
               locale = { default = "C.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt",
        efi = true, partitions = { { name = "root", size = "100%",
        type = "linux", filesystem = "ext4", mountpoint = "/" } } } } },
    users = { abuss = { name = "U E", group = "users", shell = "/usr/bin/zsh",
        environment = { packages = {
            { repo = "base", name = "zzz-user-only" } } } } },
    packages = { { repo = "base", name = "zzz-system-shell" } },
}
]])
f_ue:close()
local ue = run("_scratch_userenv.lua")
assert(pos(ue, '"zzz-system-shell"') > 0, "system package stays in the IR")
assert(not ue:find("zzz-user-only", 1, true),
       "user-environment package leaked into the system IR")
os.remove("_scratch_userenv.lua")

-- ====== local repositories: configure_repos gains repos list ======
local f_lr = assert(io.open("_scratch_localrepo.lua", "w"))
f_lr:write([[
return { repositories = { mylocal = { url = "file:///kod/repo" } } }
]])
f_lr:close()
local lr = run("../../example/eszkoz/system.lua _scratch_localrepo.lua")
assert(lr:find('"repos"', 1, true), "configure_repos must carry repos list when repositories present")
assert(lr:find('"name": "mylocal"', 1, true), "repo name must appear in repos list")
assert(lr:find('"url": "file:///kod/repo"', 1, true), "repo url must appear in repos list")
os.remove("_scratch_localrepo.lua")

-- without repositories section: repos field absent (byte-identity)
assert(not base:find('"repos"', 1, true), "configure_repos must NOT carry repos field when no repositories")

-- ====== copy_tree: local repo with src emits copy_tree BEFORE configure_repos ======
local f_ct = assert(io.open("_scratch_copytree.lua", "w"))
f_ct:write([[
return { repositories = { myrepo = { url = "file:///kod/repo", src = "vm/repo" } } }
]])
f_ct:close()
local ct = run("../../example/eszkoz/system.lua _scratch_copytree.lua")
local ct_pos = ct:find('"op": "copy_tree"', 1, true)
local cr_pos = ct:find('"op": "configure_repos"', 1, true)
assert(ct_pos, "copy_tree op must be present when repository has src")
assert(ct_pos < cr_pos, "copy_tree must precede configure_repos")
-- storage-first contract (live-VM paste round 2026-11-14): copy_tree AND
-- configure_repos emit AFTER the LAST mount (repo tree + repos.d land on the
-- mounted root, never under it) and before the writes/install that consume them
local last_mount = 0
while true do
    local nxt = ct:find('"op": "mount"', last_mount + 1, true)
    if not nxt then break end
    last_mount = nxt
end
assert(last_mount > 0, "../../example/eszkoz/system.lua storage must emit mount ops")
assert(ct_pos > last_mount and cr_pos > last_mount,
       "copy_tree and configure_repos must follow the storage mounts")
assert(cr_pos < ct:find('"op": "write_file"', 1, true)
       and cr_pos < ct:find('"op": "install_packages"', 1, true),
       "configure_repos must precede write_file and install_packages")
assert(ct:find('"dst": "/kod/repo"', 1, true), "copy_tree dst must be url minus file://")
-- repos entry must carry src (host-abs) when copy_tree was declared
assert(ct:find('"src":', 1, true), "configure_repos repos entry must carry src when copy_tree declared")
-- src must be absolute (provenance resolved against layer dir = ".")
local src_m = ct:match('"src": "([^"]+)"')
assert(src_m and src_m:sub(1,1) == "/", "copy_tree src must be absolute, got: " .. tostring(src_m))
assert(src_m:find("vm/repo", 1, true), "copy_tree src must contain the relative path")
-- no copy_tree when src absent
assert(not lr:find('"op": "copy_tree"', 1, true), "copy_tree must NOT appear when src is absent")
os.remove("_scratch_copytree.lua")

-- ====== managed files: config `files` -> write_file ops (path/content/mode) ====
local f_ft = assert(io.open("_scratch_files.lua", "w"))
f_ft:write([[
return { files = {
    sec = { path = "/etc/kodos/secrets.json", content = "{}\n", mode = "0600" },
    cfg = { path = "/etc/kodos/config.lua", content = "return {}\n" },
} }
]])
f_ft:close()
local ft = run("../../example/eszkoz/system.lua _scratch_files.lua")
assert(ft:find('"path": "/etc/kodos/config.lua"', 1, true)
       and ft:find('"content": "return {}\\n"', 1, true),
       "a files entry must emit a write_file carrying its path + content")
assert(ft:find('"mode": "0600"', 1, true), "a files entry's mode must reach the action")
assert(ft:find('"path": "/etc/kodos/config.lua"', 1, true)
       < ft:find('"path": "/etc/kodos/secrets.json"', 1, true),
       "files entries emit sorted by name (determinism)")
-- write_file is rank 7: the machine's own config must exist before the
-- generation/user ops that assume it (IR.md order)
assert(ft:find('"path": "/etc/kodos/secrets.json"', 1, true)
       < ft:find('"op": "install_packages"', 1, true),
       "files writes must precede install_packages")
os.remove("_scratch_files.lua")

-- #105: artifacts stanza emits an install_artifacts action, ~/ absolutized
local f_art = assert(io.open("_scratch_artifacts.lua", "w"))
f_art:write([[
return { artifacts = {
    { name = "mytool", src = "~/build/mytool", sha256 = string.rep("ab", 32) },
    { name = "corp", src = "https://ci.example.com/agent", sha256 = string.rep("cd", 32),
      version = "1.4.2" },
} }
]])
f_art:close()
local art = run("../../example/eszkoz/system.lua", "_scratch_artifacts.lua")
assert(art:find('"op": "install_artifacts"', 1, true), "install_artifacts action not emitted")
assert(art:find('"name": "mytool"', 1, true) and art:find('"sha256": "' .. string.rep("ab", 32) .. '"', 1, true),
       "artifact stanza must reach the action")
assert(not art:find('"src": "~/', 1, true), "~/ must be absolutized in the emitted src")
assert(art:find('"src": "https://ci.example.com/agent"', 1, true), "URL src must pass through")
assert(art:find('"version": "1.4.2"', 1, true), "declared version must reach the action")
-- rank 8: after install_packages, before create_generation
assert(art:find('"op": "install_artifacts"', 1, true) > art:find('"op": "install_packages"', 1, true)
       and art:find('"op": "install_artifacts"', 1, true) < art:find('"op": "create_generation"', 1, true),
       "install_artifacts must sit between install_packages and create_generation")
os.remove("_scratch_artifacts.lua")

-- #104: git/path pass through, nil src must not crash the emitter
local f_rel = assert(io.open("_scratch_release.lua", "w"))
f_rel:write([[
return { artifacts = {
    { name = "platypus", sha256 = string.rep("ab", 32), path = "platypus",
      git = { repo = "github:abuss/platypus", tag = "v0.2.1",
              asset = "platypus_Linux_x86_64.tar.gz" } },
} }
]])
f_rel:close()
local rel = run("../../example/eszkoz/system.lua", "_scratch_release.lua")
assert(rel:find('"git"', 1, true) and rel:find('"repo": "github:abuss/platypus"', 1, true)
       and rel:find('"tag": "v0.2.1"', 1, true) and rel:find('"asset": "platypus_Linux_x86_64.tar.gz"', 1, true),
       "git stanza must reach the action payload")
assert(rel:find('"path": "platypus"', 1, true), "path field must pass through")
os.remove("_scratch_release.lua")

-- files src: binary payloads (face/background images) travel as base64
-- with an explicit encoding tag; src resolves relative to the declaring layer
local bbin = assert(io.open("_scratch_blob.bin", "wb"))
bbin:write("\1\2\255")
bbin:close()
local s_ft = assert(io.open("_scratch_src.lua", "w"))
s_ft:write([[
return { files = {
    blob = { path = "/usr/share/blob", src = "_scratch_blob.bin" },
} }
]])
s_ft:close()
local st = run("../../example/eszkoz/system.lua _scratch_src.lua")
assert(st:find('"content": "AQL/"', 1, true)
       and st:find('"encoding": "base64"', 1, true),
       "a files src entry must emit base64 content + encoding")
os.remove("_scratch_src.lua")
os.remove("_scratch_blob.bin")

-- a service entry's stray keys are settings; without a backend settings file
-- they must abort GENERATION, naming the service (field-tested: this used to
-- surface only as an anonymous exec-time configure_service failure)
local f4 = assert(io.open("_scratch_svc.lua", "w"))
f4:write('return { services = { weirdsvc = { enable = true, typo_key = true } } }')
f4:close()
local err4
if os.getenv("KODOS_INPROCESS") == "1" then
    local ok, e = pcall(kodos_run, "generate.lua", "../../example/eszkoz/system.lua", "_scratch_svc.lua")
    err4 = ok and "" or tostring(e)
else
    local h4 = assert(io.popen((os.getenv("KODOS_LUA_CMD") or "lua") .. " generate.lua ../../example/eszkoz/system.lua _scratch_svc.lua 2>&1"))
    err4 = h4:read("*a")
    h4:close()
end
os.remove("_scratch_svc.lua")
assert(err4:find("weirdsvc: settings", 1, true),
       "settings without a backend settings file must abort with the service name")

-- flatpak ids without repos.flatpak: hard error, same strictness rule
local f3 = assert(io.open("_scratch_flatpak2.lua", "w"))
f3:write('return { packages = { { repo = "flatpak", name = "org.gimp.GIMP" } } }')
f3:close()
local err2
if os.getenv("KODOS_INPROCESS") == "1" then
    local ok, e = pcall(kodos_run, "generate.lua", "../../example/eszkoz/system.lua", "_scratch_flatpak2.lua")
    err2 = ok and "" or tostring(e)
else
    local h2 = assert(io.popen((os.getenv("KODOS_LUA_CMD") or "lua") .. " generate.lua ../../example/eszkoz/system.lua _scratch_flatpak2.lua 2>&1"))
    err2 = h2:read("*a")
    h2:close()
end
os.remove("_scratch_flatpak2.lua")
assert(err2:find("repos.flatpak is missing", 1, true),
       "flatpak packages without a declared remote must abort generation")

-- unofferable kernel variant aborts generation (no silent fallback)
local f = assert(io.open("_scratch.lua", "w"))
f:write('return { boot = { kernel = { variant = "hardened" } } }')
f:close()
local err
if os.getenv("KODOS_INPROCESS") == "1" then
    local ok, e = pcall(kodos_run, "generate.lua", "../../example/eszkoz/system.lua", "_scratch.lua")
    err = ok and "" or tostring(e)
else
    local h = assert(io.popen((os.getenv("KODOS_LUA_CMD") or "lua") .. " generate.lua ../../example/eszkoz/system.lua _scratch.lua 2>&1"))
    err = h:read("*a")
    h:close()
end
os.remove("_scratch.lua")
assert(err:find("not offered by backend", 1, true),
       "kernel variant the backend cannot offer must be a hard error")

-- ====== --inplace: storage ops filtered, rest intact ======
-- Use the layered config which exercises partition_disk/format/create_swap.
local inplace_args = "../../example/eszkoz/system.lua ../../example/eszkoz/layers/machine.lua ../../example/eszkoz/layers/user.lua --inplace"
local ip
if os.getenv("KODOS_INPROCESS") == "1" then
    ip = kodos_run("generate.lua", "../../example/eszkoz/system.lua",
        "../../example/eszkoz/layers/machine.lua",
        "../../example/eszkoz/layers/user.lua", "--inplace")
else
    local cmd2 = (os.getenv("KODOS_LUA_CMD") or "lua") .. " generate.lua "
                 .. inplace_args .. " 2>/dev/null"
    local h2 = assert(io.popen(cmd2))
    ip = h2:read("*a")
    h2:close()
    assert(#ip > 100, "inplace generator produced no output")
end

assert(not ip:find('"op": "partition_disk"', 1, true),
    "--inplace must omit partition_disk ops")
assert(not ip:find('"op": "format"', 1, true),
    "--inplace must omit format ops")
assert(not ip:find('"op": "create_swap"', 1, true),
    "--inplace must omit create_swap ops")
assert(ip:find('"op": "mount"', 1, true),
    "--inplace must KEEP mount ops (skip-if-mounted guard fires on live machine)")
assert(ip:find('"op": "configure_repos"', 1, true)
       > ip:find('"op": "mount"', 1, true),
    "--inplace must keep configure_repos, still AFTER the mounts")
assert(ip:find('"op": "install_packages"', 1, true),
    "--inplace must keep install_packages")
assert(ip:find('"op": "create_generation"', 1, true),
    "--inplace must keep create_generation")
assert(ip:find('"op": "activate_generation"', 1, true),
    "--inplace must keep activate_generation")
assert(ip:find('"op": "install_bootloader"', 1, true),
    "--inplace must keep install_bootloader")

-- Without the flag, format is still present
assert(out:find('"op": "format"', 1, true),
    "without --inplace, format must still be present")

-- ====== arch backend + serial console: unit enable, no inittab ======
local f_ar = assert(io.open("_scratch_arch.lua", "w"))
f_ar:write([[
return {
    repos = { base = { type = "arch", mirror = "https://geo.mirror.pkgbuild.com",
                       branches = { "core", "extra" } } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "archt", timezone = "UTC",
               locale = { default = "C.UTF-8" }, serial_console = true },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
}
]])
f_ar:close()
local ar = run("_scratch_arch.lua")
assert(pos(ar, '"distro": "arch"'))
-- arch fstab must CARRY the /usr bind: it is a managed write_file, so a
-- live-appended line dies on every apply (odin 2026-11-27: an apply that
-- died before install_bootloader booted without the rw bind).
assert(pos(ar, '/kod/generation/current/usr\\t/usr\\tnone\\tbind\\t0\\t0'),
       "arch fstab must generate the generation-owned /usr bind")
assert(pos(ar, '"unit": "serial-getty@ttyS0"') > pos(ar, '"op": "activate_generation"'),
       "serial console unit enables AFTER activation, like any unit")
assert(pos(ar, '"runlevel": "getty"'))
assert(not ar:find("/etc/inittab", 1, true),
       "systemd backend must never render the OpenRC inittab")
assert(pos(ar, '"linux-firmware"') and pos(ar, '"base"'))

-- ====== arch auto machine-id (odin 2026-12-05): generation /etc is read-only,
-- so PID1 cannot seed /etc/machine-id; the Arch backend must ship one. It is a
-- {MACHINE_ID} token (per-host identity, not declarable), resolved by the
-- executor. Only emitted when the config declares none (config wins). ======
assert(pos(ar, '"path": "/etc/machine-id"'), "arch backend emits /etc/machine-id")
assert(pos(ar, '"content": "{MACHINE_ID}\\n"'), "machine-id content is the token")

-- ====== btrfs subvolumes (#35): one partition, @ + @home mounts ======
local f_bt = assert(io.open("_scratch_btrfs.lua", "w"))
f_bt:write([[
return {
    repos = { base = { type = "arch", mirror = "https://geo.mirror.pkgbuild.com",
                       branches = { "core", "extra" } } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "btrt", timezone = "UTC",
               locale = { default = "C.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "root", size = "100%", type = "linux", filesystem = "btrfs",
              mountpoint = "/", subvol = "@", options = "compress=zstd",
              subvolumes = { { name = "@home", mountpoint = "/home" } } } } } } },
}
]])
f_bt:close()
local bt = run("_scratch_btrfs.lua")
assert(pos(bt, '"filesystem": "btrfs"'))
assert(pos(bt, '"subvols"') and pos(bt, '"default_subvol"'),
       "format must carry declared subvols + the root default subvol")
assert(pos(bt, "subvol=/@,compress=zstd"), "root mount takes its own subvol")
assert(pos(bt, "subvol=/@home"), "subvolume gets its own mount AND fstab entry")
os.remove("_scratch_btrfs.lua")
os.remove("_scratch_arch.lua")

-- ====== arch install media: standalone bare-metal config ======
local am = run("../../build/usb/arch-config/arch-machine.lua")
assert(pos(am, '"distro": "arch"'), "media config must select arch backend")
assert(pos(am, '"mirror": "https://mirror.rackspace.com/archlinux"'))
assert(pos(am, '"core"') and pos(am, '"extra"'), "core+extra branches")
assert(pos(am, '"device": "/dev/sda"'), "bare-metal default disk")
assert(pos(am, '"type": "grub"') and pos(am, '"efi": true'), "GRUB EFI")
assert(pos(am, '"path": "/etc/kodos/config.lua"'), "self-management config landed")
assert(pos(am, '"path": "/etc/machine-id"'), "fixed machine-id for read-only /etc")
-- the media config declares its own machine-id, so the backend must NOT also
-- emit the {MACHINE_ID} auto token: the config's id wins (no double write).
assert(not am:find("{MACHINE_ID}", 1, true),
       "config-declared machine-id must suppress the auto token")
assert(not am:find('"type": "apk"', 1, true), "no apk repo in Arch media")
assert(not am:find("APKINDEX", 1, true), "no apk index ops in Arch media")
assert(not am:find('"url": "file:///', 1, true), "no local apk repo in Arch media")
assert(pos(am, "console=tty0") and pos(am, "console=ttyS0,115200"),
       "bare-metal kernel args keep VGA and add serial console")
assert(pos(am, '"unit": "serial-getty@ttyS0"'), "bare-metal config enables serial login")
assert(not am:find('"quiet"', 1, true), "bare-metal boot is not quiet")
assert(pos(am, '"ca-certificates"'), "Arch target must ship a CA trust store")

-- ====== arch + locale.extra: IR generation includes extra locales ======
local f_ar_locale = assert(io.open("_scratch_arch_locale.lua", "w"))
f_ar_locale:write([[
return {
    repos = { base = { type = "arch", mirror = "https://geo.mirror.pkgbuild.com",
                       branches = { "core", "extra" } } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "archt", timezone = "UTC",
               locale = { default = "en_CA.UTF-8", extra = { "en_US.UTF-8", "en_GB.UTF-8" } } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
}
]])
f_ar_locale:close()
local ar_locale = run("_scratch_arch_locale.lua")
assert(pos(ar_locale, '"default": "en_CA.UTF-8"') > 0, "configure_locale has default locale")
-- Check for extra locales (may be formatted across lines)
assert(ar_locale:find('"extra"', 1, true) and ar_locale:find('"en_US.UTF-8"', 1, true), 
       "configure_locale includes extra locales field")
os.remove("_scratch_arch_locale.lua")

-- ====== alpine + locale.extra: validation rejects unsupported locale ======
-- This test verifies that generate.lua's locale whitelist validation catches
-- unsupported locales on Alpine (musl doesn't ship ja_JP.UTF-8).
local f_alpine_bad_locale = assert(io.open("_scratch_alpine_bad_locale.lua", "w"))
f_alpine_bad_locale:write([[
return {
    repos = { base = { type = "apk", mirror = "https://dl-cdn.alpinelinux.org/alpine/v3.24", branches = {} } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "alpt", timezone = "UTC",
               locale = { default = "en_US.UTF-8", extra = { "ja_JP.UTF-8" } } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/vda", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
}
]])
f_alpine_bad_locale:close()
-- Run generate.lua and capture stderr to check for error
local cmd = "lua generate.lua _scratch_alpine_bad_locale.lua 2>&1"
local h = assert(io.popen(cmd))
local err_out = h:read("*a")
h:close()
os.remove("_scratch_alpine_bad_locale.lua")
assert(err_out:find("ja_JP", 1, true) or err_out:find("unsupported locale", 1, true),
    "Alpine backend should reject unsupported locale ja_JP.UTF-8, got: " .. err_out)

-- ====== arch + desktop section: IR generation includes service and packages ======
local f_desktop = assert(io.open("_scratch_desktop.lua", "w"))
f_desktop:write([[
return {
    repos = { base = { type = "arch", mirror = "https://geo.mirror.pkgbuild.com",
                       branches = { "core", "extra" } } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "deskarch", timezone = "UTC",
               locale = { default = "en_US.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    desktop = {
        display_manager = "cosmic-greeter",
        desktops = {
            gnome = { enable = true, extra_packages = { { repo = "base", name = "gnome-tweaks" } } },
            plasma = { enable = true, extra_packages = { { repo = "base", name = "dolphin" } } },
            cosmic = { enable = true },
            xfce = { enable = true },
            sway = { enable = true }
        }
    },
}
]])
f_desktop:close()
local ar_desktop = run("_scratch_desktop.lua")
-- Verify display_manager service enable action
assert(ar_desktop:find('"op": "enable_service"', 1, true), "enable_service action must exist")
assert(ar_desktop:find('"name": "cosmic-greeter"', 1, true), 
       "cosmic-greeter service must be enabled")
-- Verify desktop extra_packages in install
assert(ar_desktop:find('"gnome-tweaks"', 1, true),
       "Desktop extra packages should be installed")
-- display_manager's own package (backend.map value) must be installed too:
-- enable_service hard-fails on a unit no shipped package provides. Within
-- the install action json.lua sorts keys, so its names array precedes the
-- "op" marker; the enable_service action's copy comes after it.
assert(pos(ar_desktop, '"cosmic-greeter"') < pos(ar_desktop, '"op": "install_packages"'),
       "display_manager package must be in the install_packages set")
-- backend-owned session sets: enabling a known desktop pulls its whole set
for _, p in ipairs({ "gnome-shell", "gdm", "gnome-session", "gnome-settings-daemon",
                     "evolution-data-server", "xdg-desktop-portal-gnome", "epiphany",
                     "gnome-keyring", "eog", "zenity",
                     "plasma-desktop", "sddm", "xdg-desktop-portal-kde",
                     "cosmic-session", "cosmic-osk",
                     "xfce4-session", "lightdm-gtk-greeter", "xfdesktop",
                     "sway", "greetd-tuigreet", "xdg-desktop-portal-wlr" }) do
    assert(ar_desktop:find('"' .. p .. '"', 1, true),
           "session set package missing: " .. p)
end
os.remove("_scratch_desktop.lua")

-- ====== enable=false desktops are inert: their extra_packages must NOT
-- leak into the install set (names_in walks the whole tree; the disabled
-- subtree must be skipped -- odin bug: +546 KDE pkgs from a switched-off
-- plasma block) ======
local f_off = assert(io.open("_scratch_desktop_off.lua", "w"))
f_off:write([[
return {
    repos = { base = { type = "arch", mirror = "https://geo.mirror.pkgbuild.com",
                       branches = { "core", "extra" } } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "offdesk", timezone = "UTC",
               locale = { default = "en_US.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    desktop = {
        display_manager = "gdm",
        desktops = {
            gnome  = { enable = true,
                       extra_packages = { { repo = "base", name = "gnome-tweaks" } } },
            plasma = { enable = false,
                       extra_packages = { { repo = "base", name = "dolphin" } } },
        }
    },
}
]])
f_off:close()
local ar_off = run("_scratch_desktop_off.lua")
assert(ar_off:find('"gnome-tweaks"', 1, true), "enabled extra must install")
assert(not ar_off:find('"dolphin"', 1, true),
       "disabled desktop's extras must not enter the install set")
assert(not ar_off:find('"sddm"', 1, true),
       "disabled plasma must enable no plasma service (DM service from display_manager is fine)")
os.remove("_scratch_desktop_off.lua")

-- ====== AUR packages: extracted from config with aur_packages() ======
local cfg_aur = {
    repos = {
        base = { type = "arch", mirror = "https://mirror.example.com/arch" },
        aur = { type = "aur", helper = "yay" }
    },
    system = { host_name = "test", locale = { default = "en_US.UTF-8" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 10 }, kernel = {} },
    storage = { devices = { disk0 = { device = "/dev/nvme0n1", type = "gpt", efi = true,
        partitions = { { name = "boot", size = "512MB", type = "esp",
            filesystem = "vfat", mountpoint = "/boot" } } } } },
    generations = { storage = "store", root = "/kod" },
    users = {
        testuser = {
            name = "Test", group = "users", home_directory = "/home/testuser", shell = "/bin/bash",
            environment = {
                packages = {
                    { repo = "base", name = "git" },
                    { repo = "aur", name = "visual-studio-code-bin" },
                    { repo = "aur", name = "quickemu" }
                }
            }
        }
    },
    packages = {}
}
local resolve = require("resolve")
local backend_aur = resolve.backend_for(cfg_aur)
local aur_list = resolve.aur_packages(cfg_aur, backend_aur)
assert(#aur_list == 2, "Should extract 2 AUR packages, got " .. #aur_list)
assert(aur_list[1] == "quickemu" and aur_list[2] == "visual-studio-code-bin",
       "AUR packages should be sorted: " .. table.concat(aur_list, ","))

-- AUR packages empty on Alpine
local cfg_alpine = {
    repos = {
        base = { type = "apk", mirror = "https://dl-cdn.alpinelinux.org/alpine/v3.24" },
    },
    system = { host_name = "test", locale = { default = "en_US.UTF-8" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 10 }, kernel = {} },
    storage = { devices = { disk0 = { device = "/dev/nvme0n1", type = "gpt", efi = true,
        partitions = { { name = "boot", size = "512MB", type = "esp",
            filesystem = "vfat", mountpoint = "/boot" } } } } },
    generations = { storage = "store", root = "/kod" },
    users = {},
    packages = {}
}
local backend_alpine = resolve.backend_for(cfg_alpine)
local aur_empty = resolve.aur_packages(cfg_alpine, backend_alpine)
assert(#aur_empty == 0, "AUR packages should be empty on Alpine, got " .. #aur_empty)

-- ====== AUR IR generation: install_aur_packages action ======
local f_aur = assert(io.open("_scratch_aur.lua", "w"))
f_aur:write([[
return {
    repos = { base = { type = "arch", mirror = "https://geo.mirror.pkgbuild.com",
                       branches = { "core", "extra" } },
              aur = { type = "aur", helper = "yay" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "aurtest", timezone = "UTC",
               locale = { default = "en_US.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    users = { testuser = { name = "Test", group = "users",
        home_directory = "/home/testuser", shell = "/bin/bash",
        environment = { packages = {
            { repo = "aur", name = "visual-studio-code-bin" },
            { repo = "aur", name = "quickemu" }
        } } } }
}
]])
f_aur:close()
local aur_ir = run("_scratch_aur.lua")
assert(aur_ir:find('"op": "install_aur_packages"', 1, true),
       "IR should include install_aur_packages action")
assert(aur_ir:find('"helper": "yay"', 1, true),
       "install_aur_packages action should have helper=yay")
assert(aur_ir:find('"visual-studio-code-bin"', 1, true),
       "install_aur_packages names should include visual-studio-code-bin")
assert(aur_ir:find('"quickemu"', 1, true),
       "install_aur_packages names should include quickemu")
assert(pos(aur_ir, '"op": "install_packages"') < pos(aur_ir, '"op": "install_aur_packages"'),
       "install_aur_packages must come AFTER install_packages")
os.remove("_scratch_aur.lua")

-- AUR packages without repos.aur must error
local f_aur2 = assert(io.open("_scratch_aur_noconf.lua", "w"))
f_aur2:write([[
return {
    repos = { base = { type = "arch", mirror = "https://geo.mirror.pkgbuild.com",
                       branches = { "core", "extra" } } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "aurtest2", timezone = "UTC",
               locale = { default = "en_US.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    users = { testuser = { name = "Test", group = "users",
        home_directory = "/home/testuser", shell = "/bin/bash",
        environment = { packages = {
            { repo = "aur", name = "visual-studio-code-bin" }
        } } } }
}
]])
f_aur2:close()
local h_aur2 = assert(io.popen((os.getenv("KODOS_LUA_CMD") or "lua") .. " generate.lua _scratch_aur_noconf.lua 2>&1"))
local err_aur2 = h_aur2:read("*a")
h_aur2:close()
os.remove("_scratch_aur_noconf.lua")
assert(err_aur2:find("AUR packages declared but repos.aur not configured", 1, true),
       "AUR packages without repos.aur must abort with the right message, got: " .. err_aur2)

-- ====== Test A: AUR packages silently dropped on Alpine ======
local f_alpine_aur = assert(io.open("_scratch_alpine_aur.lua", "w"))
f_alpine_aur:write([[
return {
    repos = { base = { type = "apk", mirror = "https://dl-cdn.alpinelinux.org/alpine/v3.24" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "alpineaur", timezone = "UTC",
               locale = { default = "en_US.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    users = { aurtest = { name = "AurTest", group = "users",
        home_directory = "/home/aurtest", shell = "/bin/bash",
        environment = { packages = {
            { repo = "base", name = "git" },
            { repo = "aur", name = "yay" }
        } } } }
}
]])
f_alpine_aur:close()
local alpine_aur_ir = run("_scratch_alpine_aur.lua")
assert(not alpine_aur_ir:find('"op": "install_aur_packages"', 1, true),
       "Alpine should not emit install_aur_packages action even with user AUR packages")
os.remove("_scratch_alpine_aur.lua")

-- ====== Test B: AUR packages at system level are dropped (Arch only) ======
local f_arch_sys_aur = assert(io.open("_scratch_arch_sys_aur.lua", "w"))
f_arch_sys_aur:write([[
return {
    repos = { base = { type = "arch", mirror = "https://geo.mirror.pkgbuild.com",
                       branches = { "core", "extra" } },
              aur = { type = "aur", helper = "yay" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "archsysaur", timezone = "UTC",
               locale = { default = "en_US.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    packages = {
        { repo = "base", name = "linux" },
        { repo = "aur", name = "some-aur-pkg" }
    },
    users = { aurtest = { name = "AurTest", group = "users",
        home_directory = "/home/aurtest", shell = "/bin/bash",
        environment = { packages = {
            { repo = "aur", name = "user-aur-pkg" }
        } } } }
}
]])
f_arch_sys_aur:close()
local arch_sys_aur_ir = run("_scratch_arch_sys_aur.lua")
-- System-level AUR package should NOT be in install_aur_packages action
assert(arch_sys_aur_ir:find('"op": "install_aur_packages"', 1, true),
       "User-level AUR packages on Arch should emit install_aur_packages action")
-- The system-level package should NOT appear anywhere in the IR (AUR packages are user-level only)
assert(not arch_sys_aur_ir:find('"some-aur-pkg"', 1, true),
       "System-level AUR package 'some-aur-pkg' must not appear anywhere in the IR")
-- User-level package must appear in install_aur_packages action
assert(arch_sys_aur_ir:find('"user-aur-pkg"', 1, true),
       "User-level AUR package 'user-aur-pkg' should appear in install_aur_packages")
os.remove("_scratch_arch_sys_aur.lua")

-- ====== arch default branches: repos.base.branches absent -> backend default
-- core+extra must land in configure_repos (apply.go requires non-empty branches) ======
local f_arch_nb = assert(io.open("_scratch_arch_nobranch.lua", "w"))
f_arch_nb:write([[
return {
    repos = { base = { type = "arch", mirror = "https://geo.mirror.pkgbuild.com" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "nbarch", timezone = "UTC",
               locale = { default = "en_US.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } }
}
]])
f_arch_nb:close()
local nb = run("_scratch_arch_nobranch.lua")
os.remove("_scratch_arch_nobranch.lua")
assert(nb:find('"branches": [', 1, true) and nb:find('"core"', 1, true)
       and nb:find('"extra"', 1, true),
       "arch config without branches must get backend-default core+extra in configure_repos")

-- ====== #94: managed hosts, static addressing passthrough, os-release ======
assert(pos(base, '"/etc/hosts"') > 0, "hosts must be a managed write_file")
assert(base:find('127.0.0.1 localhost\\n::1 localhost\\n', 1, true),
       "hosts must carry the localhost baseline")
assert(not base:find("/etc/os-release", 1, true),
       "os-release must not be touched when undeclared")

local f_net = assert(io.open("_scratch_net94.lua", "w"))
f_net:write([[
return {
    system = {
        host_entries = { ["192.168.50.2"] = { "nas.local", "nas" } },
        os_pretty_name = "Kodos Test",
        os_id = "kodos-test",
    },
    services = { networkmanager = { connections = { wired = {
        type = "ethernet",
        match = { name = "eth0" },
        ipv4 = { addresses = { "10.0.0.5/24" }, gateway = "10.0.0.1",
                 dns = { "1.1.1.1" }, domains = { "lab" } },
    } } } },
}
]])
f_net:close()
local netout = run("../../example/eszkoz/system.lua", "_scratch_net94.lua")
os.remove("_scratch_net94.lua")
assert(pos(netout, '"ipv4"') > 0, "ipv4 block must reach the IR")
assert(pos(netout, '"10.0.0.5/24"') > 0, "static address must reach the IR")
assert(pos(netout, '"eth0"') > 0, "interface match must reach the IR")
assert(netout:find('192.168.50.2 nas.local nas\\n', 1, true),
       "host_entries must render into /etc/hosts")
assert(pos(netout, 'PRETTY_NAME=') > 0 and pos(netout, 'kodos-test') > 0,
       "os-release override must be written when declared")

-- ====== deb backend: configure_repos carries suite + components ======
local f_deb = assert(io.open("_scratch_deb.lua", "w"))
f_deb:write([[
return {
    repos = { base = { type = "deb", mirror = "http://deb.example.invalid/debian",
                       suite = "trixie" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "debt", timezone = "UTC",
               locale = { default = "C.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    packages = { { repo = "base", name = "git" } },
}
]])
f_deb:close()
local deb_ir = run("_scratch_deb.lua")
assert(pos(deb_ir, '"distro": "deb"'), "deb config must select the deb backend")
assert(pos(deb_ir, '"suite": "trixie"'), "deb configure_repos must carry suite")
-- components unset -> the backend's default_components
assert(pos(deb_ir, '"contrib"') and pos(deb_ir, '"non-free-firmware"'),
       "deb configure_repos must carry the backend default components")
os.remove("_scratch_deb.lua")

-- explicit components override the backend default
local f_deb2 = assert(io.open("_scratch_deb2.lua", "w"))
f_deb2:write([[
return {
    repos = { base = { type = "deb", mirror = "http://deb.example.invalid/debian",
                       suite = "bookworm", components = { "main", "contrib" } } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "debt2", timezone = "UTC",
               locale = { default = "C.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    packages = { { repo = "base", name = "git" } },
}
]])
f_deb2:close()
local deb2_ir = run("_scratch_deb2.lua")
assert(pos(deb2_ir, '"suite": "bookworm"'), "suite passes through")
assert(pos(deb2_ir, '"contrib"') and not deb2_ir:find('"non-free-firmware"', 1, true),
       "explicit components must replace the backend default")
os.remove("_scratch_deb2.lua")

-- ====== deb backend: enabling a desktop pulls the backend session set ======
-- deb.lua M.sessions: without it generate warns "no backend session set for
-- desktop gnome" and installs nothing for the desktop. Mirrors the arch
-- session-set test above.
local f_deb_desk = assert(io.open("_scratch_deb_desktop.lua", "w"))
f_deb_desk:write([[
return {
    repos = { base = { type = "deb", mirror = "http://deb.example.invalid/debian",
                       suite = "trixie" } },
    boot = { bootloader = { type = "grub", efi = true, timeout = 5 } },
    system = { host_name = "debd", timezone = "UTC",
               locale = { default = "C.UTF-8" } },
    generations = { storage = "store", root = "/kod", keep = 5 },
    storage = { devices = { disk0 = { device = "/dev/nbd0", type = "gpt", efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp", filesystem = "vfat",
              mountpoint = "/boot", check = false },
            { name = "root", size = "100%", type = "linux", filesystem = "ext4",
              mountpoint = "/" } } } } },
    desktop = {
        display_manager = "gdm3",
        desktops = { gnome = { enable = true } },
    },
}
]])
f_deb_desk:close()
local deb_desk_ir = run("_scratch_deb_desktop.lua")
assert(deb_desk_ir:find('"task-gnome-desktop"', 1, true),
       "deb gnome session set must pull task-gnome-desktop into the install set")
os.remove("_scratch_deb_desktop.lua")

-- apk config: no suite field may leak into configure_repos
assert(not base:find('"suite"', 1, true),
       "apk configure_repos must NOT carry suite")

print("PASS: IR stream (layered config, ordered, deterministic, strict)")
