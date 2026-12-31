-- test-validate.lua — the schema must accept the real configs (base and
-- layered) and catch seeded typos/type errors. Run: lua test-validate.lua

-- #36: kodos injects these via lua/prelude.lua; bare host-lua sets them.
local k = require("kodos")
base, flatpak, aur, extend = k.base, k.flatpak, k.aur, k.extend

local resolve = require("resolve")
local validate = require("validate")

local function must_pass(files, label)
    local errs = validate.validate(resolve.load(files))
    if #errs > 0 then
        for _, e in ipairs(errs) do print("unexpected: " .. e) end
        print("FAIL: " .. label .. " must validate clean")
        os.exit(1)
    end
end

-- 1. the real configs, both forms, layered
must_pass({ "../../example/eszkoz/system.lua" }, "modular base")
must_pass({ "../../example/eszkoz/configuration.lua" }, "monolithic")
must_pass({ "../../example/eszkoz/system.lua", "../../example/eszkoz/layers/machine.lua", "../../example/eszkoz/layers/user.lua" }, "layered")

-- helper: validate base + scratch layer, assert error substrings appear
local function scratch_layer(name, body)
    local f = assert(io.open(name, "w"))
    f:write(body)
    f:close()
    local errs = validate.validate(resolve.load({ "../../example/eszkoz/system.lua", name }))
    os.remove(name)
    local function has(sub)
        for _, e in ipairs(errs) do
            if e:find(sub, 1, true) then return true end
        end
        return false, table.concat(errs, " | ")
    end
    return has
end

-- 2. typo'd section, wrong types, untagged package, repo enum
local has = scratch_layer("_scratch_v1.lua", [[
return {
    serives = { ssh = { enable = true } },
    boot = { bootloader = { timeout = "ten" } },
    services = { ssh = { enable = "yes" } },
    packages = { "git" },
    repos = { flatpak = { type = "apk", name = "x", url = "y" } },
}
]])
assert(has("$.serives: unknown key (typo?)"), "top-level typo not caught")
assert(has("$.boot.bootloader.timeout: expected number, got string"),
       "timeout type not caught")
assert(has("$.services.ssh.enable: expected bool, got string"),
       "enable type not caught")
assert(has("expected tagged package"), "untagged package not caught")
assert(has("$.repos.flatpak.type: must be one of: flatpak"),
       "flatpak repo enum not caught")

-- 3. missing required fields
has = scratch_layer("_scratch_v2.lua", [[
return {
    services = { novnc = { packages = { { repo = "base", name = "novnc" } } } },
    users = { bob = { group = "users" } },
    storage = { devices = { disk1 = { partitions = {
        { name = "p1", size = "1G", type = "linux" } } } } },
}
]])
assert(has("$.services.novnc.enable: missing required field"),
       "service without enable not caught")
assert(has("$.users.bob.name: missing required field"),
       "user without name not caught")
assert(has("$.storage.devices.disk1.device: missing required field"),
       "new disk without device not caught")
assert(has("$.storage.devices.disk1.partitions[1].filesystem: missing required field"),
       "partition without filesystem not caught")

-- 3b. network mounts: type, source, and absolute mountpoint are constrained.
has = scratch_layer("_scratch_vnetwork.lua", [[
return { storage = { mounts = {
    { source = "server:/ok", type = "sshfs", mountpoint = "/mnt/ok" },
    { source = "", type = "nfs", mountpoint = "/mnt/empty" },
    { source = "//server/share", type = "cifs", mountpoint = "mnt/relative" },
} } }
]])
assert(has("$.storage.mounts[1].type: must be one of: nfs, cifs"),
       "network mount type enum not enforced")
assert(has("$.storage.mounts[2].source: must not be empty"),
       "network mount source must not be empty")
assert(has("$.storage.mounts[3].mountpoint: must be an absolute path"),
       "network mountpoint must be absolute")

has = scratch_layer("_scratch_vnetwork_scalar.lua", [[
return { storage = { mounts = true } }
]])
assert(has("$.storage.mounts: expected list, got boolean"),
       "non-list storage.mounts must return a schema error")

has = scratch_layer("_scratch_vstorage_scalar.lua", [[
return { storage = true }
]])
assert(has("$.storage: expected dict, got bool"),
       "non-dict storage must return a schema error, not crash")

-- 4. service settings must be scalar; environment section is closed
has = scratch_layer("_scratch_v3.lua", [[
return {
    services = { ssh = { deep = { nested = 1 } } },
    users = { abuss = { environment = { configg = {} } } },
}
]])
assert(has("$.services.ssh.deep: service settings values must be scalar"),
       "nested service settings not caught")
assert(has("$.users.abuss.environment.configg: unknown key (typo?)"),
       "environment typo not caught")

-- 4b. networking connections: wifi needs a psk SECRET REFERENCE, a literal
--     psk must fail (raw secrets are inexpressible), enum enforced
has = scratch_layer("_scratch_v5.lua", [[
return {
    services = { networkmanager = { connections = {
        cabin = { type = "wifi", ssid = "cabin" },
        leak = { type = "wifi", ssid = "x", psk = "hunter2" },
        bogus = { type = "fiber" },
    } } },
}
]])
assert(has("connections.cabin: wifi needs psk"), "wifi without psk not caught")
assert(has("connections.leak.psk: expected dict, got string"),
       "literal psk not caught")
assert(has("connections.bogus.type: must be one of: wifi, ethernet"),
       "connection type enum not caught")

-- 5. valid: layer service overlay without enable (inherited from base) passes
has = scratch_layer("_scratch_v4.lua", [[
return { services = { audio = { packages = { { repo = "base", name = "htop" } } } } }
]])
local ok, why = has("NO-SUBSTR")
assert(ok == false, "should have no errors, got: " .. tostring(why))

-- 6. repositories: valid file:// entry passes; wrong type / unknown key caught
has = scratch_layer("_scratch_v6.lua", [[
return { repositories = { mylocal = { url = "file:///kod/repo" } } }
]])
local ok6, why6 = has("NO-SUBSTR")
assert(ok6 == false, "repositories with valid file:// url must pass, got: " .. tostring(why6))

has = scratch_layer("_scratch_v7.lua", [[
return { repositories = { mylocal = { url = 42 } } }
]])
assert(has("$.repositories.mylocal.url: expected string"), "repositories url non-string not caught")

has = scratch_layer("_scratch_v7b.lua", [[
return { repositories = { mylocal = { url = "https://example.com" } } }
]])
assert(has("$.repositories.mylocal: url must start with file:///"), "https:// url not rejected")

has = scratch_layer("_scratch_v7c.lua", [[
return { repositories = { mylocal = { url = "file:/abs" } } }
]])
assert(has("$.repositories.mylocal: url must start with file:///"), "file:/abs url not rejected")

has = scratch_layer("_scratch_v8.lua", [[
return { repositories = { mylocal = { url = "file:///x", extra = "bad" } } }
]])
assert(has("$.repositories.mylocal.extra: unknown key"), "repositories unknown key not caught")

has = scratch_layer("_scratch_v9.lua", [[
return { repositories = { mylocal = { url = "file:///x" } },
         packages = { { repo = "typo", name = "foo" } } }
]])
assert(has("unknown repo 'typo'"), "tagged package with unknown repo not caught")

-- files entries (the machine's own /etc files, Task 13): write_file paths are
-- target-root-absolute, and an unparsable mode would abort a live stream
has = scratch_layer("_scratch_v10.lua", [[
return { files = {
    cfg = { path = "etc/kodos/config.lua", content = "return {}" },
    sec = { path = "/etc/kodos/secrets.json", content = "{}", mode = "600rw" },
} }
]])
assert(has("$.files.cfg: path must be absolute"), "relative files path not rejected")
assert(has('$.files.sec: mode must be an octal string'), "non-octal files mode not rejected")

-- files content XOR src: src is the generator-read file variant (binary
-- payloads); an entry must carry exactly one of the two
has = scratch_layer("_scratch_v10b.lua", [[
return { files = {
    both = { path = "/etc/a", content = "x", src = "b.bin" },
    none = { path = "/etc/b" },
} }
]])
assert(has("$.files.both: must set exactly one of content or src"), "content+src not rejected")
assert(has("$.files.none: must set exactly one of content or src"), "missing content and src not rejected")

-- environment.files: the system home layer seeds the user profile (the seed
-- userconf.lua consumes); paths carry the user-config guards, not absolute
has = scratch_layer("_scratch_v10c.lua", [[
return { users = { abuss = { environment = { files = {
    good = { path = ".ssh/authorized_keys", content = "x" },
    bad = { path = "/absolute/escape", content = "x" },
    up = { path = "a/../out", content = "x" },
} } } } }
]])
assert(not has("$.users.abuss.environment.files.good"), "valid environment.files seed rejected")
assert(has("$.users.abuss.environment.files.bad.path: must stay inside $HOME"),
       "absolute environment.files path not rejected")
assert(has("$.users.abuss.environment.files.up.path: must stay inside $HOME"),
       "escaping environment.files path not rejected")

-- environment.fetch + files.link: dotfile trees come from fetched repos;
-- link is a third file kind (XOR with content/src) and every fetch:
-- reference (link or src) must name a declared fetch entry
has = scratch_layer("_scratch_v10d.lua", [[
return { users = { abuss = { environment = {
    fetch = { dotconfig = { type = "git", url = "https://example.org/dotconfig.git",
        ref = "main" } },
    files = {
        zshrc = { path = ".zshrc", link = "fetch:dotconfig/zsh/.zshrc" },
        nvim = { path = ".config/nvim", link = "fetch:dotconfig/neovim/.config/nvim" },
        copied = { path = ".copied", src = "fetch:dotconfig/zsh/.zshrc" },
        plain = { path = ".plain", link = "relative/target" },
        undecl = { path = ".u", link = "fetch:nope/some/file" },
        srcundecl = { path = ".s", src = "fetch:nope/some/file" },
        triple = { path = ".t", content = "c", link = "fetch:dotconfig/a" },
    } } } } }
]])
assert(not has("$.users.abuss.environment.files.zshrc"), "valid link entry rejected")
assert(not has("$.users.abuss.environment.files.nvim"), "valid tree link entry rejected")
assert(not has("$.users.abuss.environment.files.copied"), "valid fetch: src entry rejected")
assert(has("$.users.abuss.environment.files.plain.link: must be a fetch: reference"),
       "non-fetch: link not rejected")
assert(has("$.users.abuss.environment.files.undecl.link: references undeclared fetch: nope"),
       "link to undeclared fetch not rejected")
assert(has("$.users.abuss.environment.files.srcundecl.src: references undeclared fetch: nope"),
       "src to undeclared fetch not rejected")
assert(has("$.users.abuss.environment.files.triple: must set exactly one of content, src or link"),
       "content+link not rejected")

-- fetch entry shape: git is the only type, url required, ref optional;
-- names become directory components under ~/.kodos/fetch, so they stay simple
has = scratch_layer("_scratch_v10e.lua", [[
return { users = { abuss = { environment = {
    fetch = {
        ok = { type = "git", url = "https://example.org/x.git" },
        nourl = { type = "git" },
        badtype = { type = "svn", url = "https://example.org/x" },
        ["na/me"] = { type = "git", url = "https://example.org/x" },
    } } } } }
]])
assert(not has("$.users.abuss.environment.fetch.ok"), "valid fetch entry rejected")
assert(has("$.users.abuss.environment.fetch.nourl.url: missing required field"),
       "fetch without url not rejected")
assert(has("$.users.abuss.environment.fetch.badtype.type: must be one of: git"),
       "non-git fetch type not rejected")
assert(has("$.users.abuss.environment.fetch.na/me: name must be a simple directory name"),
       "fetch name with a slash not rejected")

-- Test: locale.extra as optional list
has = scratch_layer("_scratch_v11.lua", [[
return {
    repos = { base = { type = "apk", mirror = "https://dl-cdn.alpinelinux.org/alpine/v3.24", branches = {} } },
    system = {
        host_name = "test",
        locale = {
            default = "en_US.UTF-8",
            extra = { "en_GB.UTF-8", "en_CA.UTF-8" }
        }
    },
    boot = { bootloader = { type = "grub", efi = true, timeout = 10 },
        kernel = {} },
    storage = { devices = { disk0 = { device = "/dev/sda", type = "gpt", efi = true,
        partitions = { { name = "boot", size = "512MB", type = "esp",
            filesystem = "vfat", mountpoint = "/boot", check = false } } } } },
    generations = { storage = "store", root = "/kod" },
    users = {},
    packages = {}
}
]])
-- Should now validate without error (no extra field errors)
assert(not has("extra: unknown key"), "locale.extra should now be a valid field")

-- Test: desktop section with display_manager and desktops
has = scratch_layer("_scratch_v12.lua", [[
return {
    repos = { base = { type = "arch", mirror = "https://mirror.rackspace.com/archlinux", branches = {} } },
    system = {
        host_name = "test",
        locale = { default = "en_US.UTF-8" }
    },
    boot = { bootloader = { type = "systemd-boot", efi = true, timeout = 10 },
        kernel = {} },
    storage = { devices = { disk0 = { device = "/dev/nvme0n1", type = "gpt", efi = true,
        partitions = { { name = "boot", size = "512MB", type = "esp",
            filesystem = "vfat", mountpoint = "/boot" } } } } },
    generations = { storage = "store", root = "/kod" },
    desktop = {
        display_manager = "cosmic-greeter",
        desktops = {
            gnome = {
                enable = true,
                extra_packages = { { repo = "base", name = "gnome-tweaks" } }
            },
            cosmic = {
                enable = true
            }
        }
    },
    users = {},
    packages = {}
}
]])
-- Should now validate without error (no desktop field errors)
assert(not has("desktop: unknown key"), "desktop section should be a valid field")

-- Test: AUR packages in user environment
has = scratch_layer("_scratch_v13.lua", [[
return {
    repos = { base = { type = "arch", mirror = "https://mirror.rackspace.com/archlinux", branches = {} } },
    system = { host_name = "test", locale = { default = "en_US.UTF-8" } },
    boot = { bootloader = { type = "systemd-boot", efi = true, timeout = 10 },
        kernel = {} },
    storage = { devices = { disk0 = { device = "/dev/nvme0n1", type = "gpt", efi = true,
        partitions = { { name = "boot", size = "512MB", type = "esp",
            filesystem = "vfat", mountpoint = "/boot" } } } } },
    generations = { storage = "store", root = "/kod" },
    users = {
        testuser = {
            name = "Test User",
            group = "users",
            home_directory = "/home/testuser",
            shell = "/bin/bash",
            create_home = true,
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
]])
-- Should validate without error (tagged_list already allows any repo string)
assert(not has("repo.*aur.*unknown"), "AUR packages in user environment should be valid")

-- Test: repos.aur with type="aur" and helper="yay" passes schema validation
has = scratch_layer("_scratch_v14.lua", [[
return {
    repos = { base = { type = "arch", mirror = "https://mirror.rackspace.com/archlinux", branches = {} },
        aur = { type = "aur", helper = "yay" } },
    system = { host_name = "test", locale = { default = "en_US.UTF-8" } },
    boot = { bootloader = { type = "systemd-boot", efi = true, timeout = 10 },
        kernel = {} },
    storage = { devices = { disk0 = { device = "/dev/nvme0n1", type = "gpt", efi = true,
        partitions = { { name = "boot", size = "512MB", type = "esp",
            filesystem = "vfat", mountpoint = "/boot" } } } } },
    generations = { storage = "store", root = "/kod" },
    users = {},
    packages = {}
}
]])
local ok14, why14 = has("NO-SUBSTR")
assert(ok14 == false, "repos.aur with type='aur' and helper='yay' should be valid, got: " .. tostring(why14))

-- Test: repos.aur with wrong type enum must fail
has = scratch_layer("_scratch_v15.lua", [[
return {
    repos = { base = { type = "arch", mirror = "https://mirror.rackspace.com/archlinux", branches = {} },
        aur = { type = "apk", helper = "yay" } },
    system = { host_name = "test", locale = { default = "en_US.UTF-8" } },
    boot = { bootloader = { type = "systemd-boot", efi = true, timeout = 10 },
        kernel = {} },
    storage = { devices = { disk0 = { device = "/dev/nvme0n1", type = "gpt", efi = true,
        partitions = { { name = "boot", size = "512MB", type = "esp",
            filesystem = "vfat", mountpoint = "/boot" } } } } },
    generations = { storage = "store", root = "/kod" },
    users = {},
    packages = {}
}
]])
assert(has("$.repos.aur.type: must be one of: aur"), "aur repo with wrong type enum should fail")

-- Test: repos.aur with missing helper must fail
has = scratch_layer("_scratch_v16.lua", [[
return {
    repos = { base = { type = "arch", mirror = "https://mirror.rackspace.com/archlinux", branches = {} },
        aur = { type = "aur" } },
    system = { host_name = "test", locale = { default = "en_US.UTF-8" } },
    boot = { bootloader = { type = "systemd-boot", efi = true, timeout = 10 },
        kernel = {} },
    storage = { devices = { disk0 = { device = "/dev/nvme0n1", type = "gpt", efi = true,
        partitions = { { name = "boot", size = "512MB", type = "esp",
            filesystem = "vfat", mountpoint = "/boot" } } } } },
    generations = { storage = "store", root = "/kod" },
    users = {},
    packages = {}
}
]])
assert(has("$.repos.aur.helper: missing required field"), "aur repo without helper should fail")

-- #94: static addressing, interface binding, hosts/os-release identity keys
local function scratch_file(name, body)
    local f = assert(io.open(name, "w"))
    f:write(body)
    f:close()
    return name
end

must_pass({ "../../example/eszkoz/system.lua",
    scratch_file("_scratch_net1.lua", [[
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
                 dns = { "1.1.1.1", "8.8.8.8" }, domains = { "lab" } },
        ipv6 = { addresses = { "fd00::5/64" } },
    } } } },
}
]]) }, "static network + identity keys")
os.remove("_scratch_net1.lua")

has = scratch_layer("_scratch_net2.lua", [[
return {
    services = { networkmanager = { connections = { wired = {
        type = "ethernet",
        ipv4 = { gateway = "10.0.0.1" },
    } } } },
}
]])
assert(has("addresses"), "ipv4 block without addresses not caught")

has = scratch_layer("_scratch_net3.lua", [[
return {
    services = { networkmanager = { connections = { wired = {
        type = "ethernet",
        ipvs = { addresses = { "10.0.0.5/24" } },
    } } } },
}
]])
assert(has("unknown key"), "typo'd connection key not caught")

has = scratch_layer("_scratch_net4.lua", [[
return {
    services = { ssh = { connections = { wired = { type = "ethernet" } } } },
}
]])
assert(has("connections are only supported on the networkmanager service"),
       "connections under a non-networkmanager service not caught")

has = scratch_layer("_scratch_net5.lua", [[
return {
    services = { networkmanager = { enable = false,
        connections = { wired = { type = "ethernet" } } } },
}
]])
assert(has("connections declared but the service is not enabled"),
       "connections without enable not caught")

has = scratch_layer("_scratch_net6.lua", [[
return {
    system = { host_entries = { ["192.168.50.2"] = "nas.local" } },
}
]])
assert(has("192.168.50.2"), "host_entries scalar value not caught")

has = scratch_layer("_scratch_net7.lua", [[
return {
    services = { networkmanager = { connections = { wired = {
        type = "ethernet",
        ipv4 = { addresses = {} },
    } } } },
}
]])
assert(has("at least one address"),
       "empty addresses list not caught (silent no-op manual profile)")

has = scratch_layer("_scratch_net8.lua", [[
return {
    services = { networkmanager = { connections = { wired = {
        type = "ethernet",
        match = { mac = "00:11:22:33:44:5Z" },
    } } } },
}
]])
assert(has("mac must be"), "malformed mac not caught")

-- #105: artifacts section
has = scratch_layer("_scratch_art1.lua", [[
return {
    artifacts = {
        { name = "mytool", src = "/home/u/build/mytool", sha256 = string.rep("ab", 32) },
        { name = "corp", src = "https://ci.example.com/agent-1.4.2", sha256 = string.rep("cd", 32),
          version = "1.4.2", into = "bin" },
        { name = "hometool", src = "~/build/hometool", sha256 = string.rep("ef", 32) },
    },
}
]])
local ok, why = has("$.artifacts")
assert(not ok, "good artifacts stanza rejected: " .. tostring(why))

has = scratch_layer("_scratch_art2.lua", [[
return { artifacts = { { name = "a", src = "/x/a" } } }
]])
assert(has("$.artifacts[1].sha256: missing required field"), "missing sha256 not caught")

has = scratch_layer("_scratch_art3.lua", [[
return { artifacts = { { name = "a", src = "/x/a", sha256 = "deadbeef" } } }
]])
assert(has("artifacts") and has("sha256"), "short sha not caught")

has = scratch_layer("_scratch_art4.lua", [[
return { artifacts = { { name = "a", src = "./rel/path", sha256 = string.rep("ab", 32) } } }
]])
assert(has("artifacts") and has("src"), "relative src not caught")

has = scratch_layer("_scratch_art5.lua", [[
return { artifacts = { { name = "a", src = "/x/a", sha256 = string.rep("ab", 32), into = "lib" } } }
]])
assert(has("artifacts") and has("into"), "bad into not caught")

has = scratch_layer("_scratch_art6.lua", [[
return {
    packages = { { repo = "base", name = "mytool" } },
    artifacts = { { name = "mytool", src = "/x/mytool", sha256 = string.rep("ab", 32) } },
}
]])
assert(has("artifacts") and has("mytool"), "artifact/package name collision not caught")

has = scratch_layer("_scratch_art7.lua", [[
return { artifacts = {
    { name = "dup", src = "/x/1", sha256 = string.rep("ab", 32) },
    { name = "dup", src = "/x/2", sha256 = string.rep("cd", 32) },
} }
]])
assert(has("artifacts") and has("dup"), "duplicate artifact names not caught")

-- #105 user-side: validateUser runs the same artifact guards as the system
local uerrs = validate.validateUser({ artifacts = { { name = "a", src = "./rel", sha256 = string.rep("ab", 32) } } })
local function umsg(es) local t = {} for _, e in ipairs(es) do t[#t + 1] = e end return table.concat(t, " | ") end
assert(umsg(uerrs):find("artifacts", 1, true) and umsg(uerrs):find("src", 1, true),
       "user-side relative src not caught: " .. umsg(uerrs))
uerrs = validate.validateUser({ artifacts = { { name = "a", src = "/x/a" } } })
assert(umsg(uerrs):find("sha256", 1, true), "user-side missing sha256 not caught: " .. umsg(uerrs))
uerrs = validate.validateUser({
    packages = { { repo = "base", name = "dup" } },
    artifacts = { { name = "dup", src = "/x/dup", sha256 = string.rep("ab", 32) } },
})
assert(umsg(uerrs):find("collides", 1, true), "user-side collision not caught: " .. umsg(uerrs))

-- #104: git stanzas (host explicit via the repo scheme prefix)
has = scratch_layer("_scratch_rel1.lua", [[
return { artifacts = { { name = "p", sha256 = string.rep("ab", 32),
  git = { repo = "github:o/r", tag = "v1", asset = "p_linux.tar.gz" } } } }
]])
local ok2, why2 = has("$.artifacts")
assert(not ok2, "good git stanza rejected: " .. tostring(why2))

has = scratch_layer("_scratch_rel2.lua", [[
return { artifacts = { { name = "p", src = "/x/p", sha256 = string.rep("ab", 32),
  git = { repo = "github:o/r", tag = "v1", asset = "p.tar.gz" } } } }
]])
assert(has("exactly one of src or git"), "src+git together not caught")

has = scratch_layer("_scratch_rel3.lua", [[
return { artifacts = { { name = "p", sha256 = string.rep("ab", 32),
  version = "1" } } }
]])
assert(has("exactly one of src or git"), "neither src nor git not caught")

has = scratch_layer("_scratch_rel4.lua", [[
return { artifacts = { { name = "p",
  git = { repo = "github:o/r", tag = "v1", asset = "p.tar.gz" } } } }
]])
assert(has("tag and sha256 must both be present"), "tag without sha not caught")

has = scratch_layer("_scratch_rel5.lua", [[
return { artifacts = { { name = "p", sha256 = string.rep("ab", 32),
  git = { repo = "github:o/r", asset = "p.tar.gz" } } } }
]])
assert(has("tag and sha256 must both be present"), "sha without tag not caught")

has = scratch_layer("_scratch_rel6.lua", [[
return { artifacts = { { name = "p",
  git = { repo = "github:o/r" } } } }
]])
assert(has("$.artifacts[1].git.asset: missing required field"), "git without asset not caught")

-- opt-in latest (no tag, no sha) is VALID config
has = scratch_layer("_scratch_rel7.lua", [[
return { artifacts = { { name = "p",
  git = { repo = "github:o/r", asset = "p.tar.gz" } } } }
]])
local ok3, why3 = has("$.artifacts")
assert(not ok3, "opt-in latest rejected: " .. tostring(why3))

-- the host must be named explicitly, and only github: exists for now
has = scratch_layer("_scratch_rel8.lua", [[
return { artifacts = { { name = "p", sha256 = string.rep("ab", 32),
  git = { repo = "gitlab:o/r", tag = "v1", asset = "p.tar.gz" } } } }
]])
assert(has("unsupported host 'gitlab'"), "non-github host scheme not caught")

has = scratch_layer("_scratch_rel9.lua", [[
return { artifacts = { { name = "p", sha256 = string.rep("ab", 32),
  git = { repo = "o/r", tag = "v1", asset = "p.tar.gz" } } } }
]])
assert(has("missing host prefix"), "repo without host prefix not caught")

-- user-side sees the same pairing guards
uerrs = validate.validateUser({ artifacts = { { name = "a",
    git = { repo = "github:o/r", tag = "v1", asset = "a.tar.gz" } } } })
assert(umsg(uerrs):find("tag and sha256 must both be present"),
       "user-side tag-without-sha not caught: " .. umsg(uerrs))

-- repo names reserved for the artifact provenance badges (#104 M7):
-- a config repo literally named github/artifact would steal package
-- pins past the badge-based collision guard in install_artifacts.
local hasResv = scratch_layer("_scratch_reserved.lua", [[
return { repositories = { github = { url = "file:///x" } } }
]])
assert(hasResv("$.repositories.github"), "repo named github must be rejected")

-- deb repo: suite is required (fail-closed at validation, not at fetch
-- time); components is an optional strlist either way
has = scratch_layer("_scratch_deb1.lua", [[
return { repos = { base = { type = "deb", mirror = "http://deb.example.invalid/debian" } } }
]])
assert(has("$.repos.base.suite"), "deb config without suite not caught")

has = scratch_layer("_scratch_deb2.lua", [[
return { repos = { base = { type = "deb", mirror = "http://deb.example.invalid/debian",
    suite = "trixie" } } }
]])
local okd, whyd = has("NO-SUBSTR")
assert(okd == false, "deb config with suite must pass, got: " .. tostring(whyd))

has = scratch_layer("_scratch_deb3.lua", [[
return { repos = { base = { type = "deb", mirror = "http://deb.example.invalid/debian",
    suite = "trixie", components = { "main" } } } }
]])
local okd3, whyd3 = has("NO-SUBSTR")
assert(okd3 == false, "deb config with components must pass, got: " .. tostring(whyd3))

print("PASS: schema validation (clean configs + AUR validation test)")
