-- generate.lua — reference Lua generator: merged config (+layers) + backend
-- -> IR action stream (contract: IR.md). Pure data transformation: it
-- decides WHAT and in what ORDER; the compiled executor decides HOW.
-- Usage: lua generate.lua <config.lua> [layer.lua ...] > actions.json
local resolve = require("resolve")
local validate = require("validate")
local json = require("json")
local b64 = require("b64")

-- Strip --inplace from args before config loading
local inplace = false
local filtered_args = {}
for _, v in ipairs(arg) do
    if v == "--inplace" then inplace = true
    else filtered_args[#filtered_args + 1] = v end
end
arg = filtered_args

-- Track provenance: for each layer file, capture its own repositories table
-- (before merge) so we can resolve relative src paths against that layer's dir.
-- Last declaration of a name wins (mirrors the merge order).
local repo_src_provenance = {} -- name -> absolute src path
local file_src_provenance = {} -- files entry name -> absolute src path
do
    -- capture cwd once; layer paths relative to it or to their own dir
    -- ponytail: dofile re-executes each layer; layers assumed pure data (return table only); revisit if layers ever acquire side effects
    local cwd_h = io.popen("pwd")
    local cwd = cwd_h:read("*l")
    cwd_h:close()
    for _, p in ipairs(arg) do
        local layer = dofile(p)
        if type(layer) == "table" then
            local layer_dir = p:match("^(.*)/[^/]+$") or "."
            if layer_dir:sub(1,1) ~= "/" then
                layer_dir = cwd .. "/" .. layer_dir
            end
            for name, entry in pairs(layer.repositories or {}) do
                if type(entry) == "table" and entry.src then
                    local src = entry.src
                    if src:sub(1, 1) ~= "/" then
                        src = layer_dir .. "/" .. src
                    end
                    repo_src_provenance[name] = src
                end
            end
            for name, entry in pairs(layer.files or {}) do
                if type(entry) == "table" and type(entry.src) == "string" then
                    local src = entry.src
                    if src:sub(1, 1) ~= "/" then
                        src = layer_dir .. "/" .. src
                    end
                    file_src_provenance[name] = src
                end
            end
        end
    end
end

local conf = resolve.load(arg)

-- schema-validate the MERGED config before anything generates
local serrs = validate.validate(conf)
if #serrs > 0 then
    for _, e in ipairs(serrs) do io.stderr:write("SCHEMA ERROR: " .. e .. "\n") end
    os.exit(1)
end

local backend = resolve.backend_for(conf)

local inplace_skip = { partition_disk = true, format = true, create_swap = true }
local actions = {}
local function act(op, f)
    if inplace and inplace_skip[op] then return end
    f = f or {}
    f.op = op
    actions[#actions + 1] = f
end

-- ====== 1-4. storage: partition, format, swap, mount ======
local dnames = {}
for k in pairs(conf.storage.devices) do dnames[#dnames + 1] = k end
table.sort(dnames)
local mounts, swaps = {}, {}
for _, dn in ipairs(dnames) do
    local d = conf.storage.devices[dn]
    local parts = {}
    for i, p in ipairs(d.partitions) do
        parts[i] = { index = i, name = p.name, size = p.size, type = p.type }
    end
    act("partition_disk", { device = d.device, table = d.type, efi = d.efi,
                            partitions = parts })
    for i, p in ipairs(d.partitions) do
        -- nvme/mmcblk style disks number partitions with a 'p' separator
        local part = d.device .. (d.device:match("%d$") and "p" or "") .. i
        if p.type == "linux-swap" then
            act("create_swap", { partition = part })
            swaps[#swaps + 1] = { part = part, point = "none", fs = "swap",
                                  options = "sw", pass = 0 }
        else
            -- btrfs subvolumes (spike #35): declared subvols are created by
            -- the format op right after mkfs; default_subvol is where "/"
            -- (and thus root=UUID at boot) lands.
            local subvols, dflt = {}, nil
            if p.subvol then subvols[#subvols + 1] = p.subvol; dflt = p.subvol end
            for _, s in ipairs(p.subvolumes or {}) do subvols[#subvols + 1] = s.name end
            act("format", { partition = part, filesystem = p.filesystem,
                subvols = #subvols > 0 and subvols or nil,
                default_subvol = dflt })
            if p.mountpoint then
                local opts = p.options or "defaults"
                if p.subvol and not opts:find("subvol") then
                    opts = "subvol=/" .. p.subvol .. "," .. opts
                end
                mounts[#mounts + 1] = { part = part, point = p.mountpoint,
                    fs = p.filesystem, options = opts,
                    pass = p.check == false and 0
                           or (p.mountpoint == "/" and 1 or 2) }
            end
            for _, s in ipairs(p.subvolumes or {}) do
                mounts[#mounts + 1] = { part = part, point = s.mountpoint,
                    fs = p.filesystem,
                    options = "subvol=/" .. s.name .. (s.options and "," .. s.options or ""),
                    pass = s.check == false and 0 or 2 }
            end
        end
    end
end
-- mount root before children (shortest path first)
table.sort(mounts, function(a, b)
    return #a.point < #b.point or (#a.point == #b.point and a.point < b.point)
end)
for _, m in ipairs(mounts) do
    act("mount", { partition = m.part, point = m.point, options = m.options })
end

-- /tmp is session state, not generation content: mounting it here makes it a
-- mountpoint during activation (which then leaves live /tmp alone instead of
-- symlinking it into /kod/generation/current). fstab remounts it fresh on
-- every boot. /var/tmp stays one shared on-disk directory.
local tmpfs_options = "mode=1777,nosuid,nodev,size=25%"
act("mount", { partition = "tmpfs", point = "/tmp", filesystem = "tmpfs",
               options = tmpfs_options })

-- ====== 5. repos: copy_tree* + configure_repos, AFTER the storage mounts ======
-- Both write INTO the target root (<root>/kod/repo, <root>/etc/apk/
-- repositories + repos.d): at bootstrap they must land on the MOUNTED root,
-- otherwise the root mount covers whatever they wrote into the unmounted
-- root dir (live-VM paste round 2026-11-14: repo tree + repos.d vanished
-- under the fresh /; the scratch tmpfs pre-mounts masked this). One copy_tree
-- per local repo entry that declares src; copy_tree (#5) stays BEFORE
-- configure_repos (#6) so the repo tree exists before apk resolves it.
local configure_repos_act = {
    type = conf.repos.base.type,
    mirror = conf.repos.base.mirror,
    branches = conf.repos.base.branches or backend.repo_branches,
    suite = conf.repos.base.suite,
    components = conf.repos.base.components or backend.default_components,
}
if conf.repositories then
    local rnames = {}
    for n in pairs(conf.repositories) do rnames[#rnames + 1] = n end
    table.sort(rnames)
    if #rnames > 0 then
        local repos_list = {}
        for _, n in ipairs(rnames) do
            local entry = { name = n, url = conf.repositories[n].url }
            -- emit copy_tree before configure_repos if src was declared
            if repo_src_provenance[n] then
                local url = conf.repositories[n].url
                local dst = url:gsub("^file://", "")
                act("copy_tree", { name = n, src = repo_src_provenance[n], dst = dst })
                entry.src = repo_src_provenance[n] -- host-abs path for executor apk resolution
            end
            repos_list[#repos_list + 1] = entry
        end
        configure_repos_act.repos = repos_list
    end
end
act("configure_repos", configure_repos_act)

-- ====== 7. derived files: fstab, hostname ======
-- Device names are install-time identities (nbd under the installer); the
-- executor expands {UUID:<device>} placeholders via blkid at write_file
-- time, so the guest fstab uses stable UUID= sources.
local fstab = {}
for _, m in ipairs(mounts) do
    fstab[#fstab + 1] = table.concat(
        { "{UUID:" .. m.part .. "}", m.point, m.fs, m.options, 0, m.pass }, "\t")
end
for _, s in ipairs(swaps) do
    fstab[#fstab + 1] = table.concat(
        { "{UUID:" .. s.part .. "}", s.point, s.fs, s.options, 0, 0 }, "\t")
end

-- Remote mounts are fstab-owned only: never emit runtime mount actions that
-- could make apply depend on a currently reachable server. _netdev delays
-- boot-time mounting until networking; nofail keeps an unavailable share from
-- failing the boot. Preserve declared option order and de-duplicate safeguards.
local network_mounts = {}
for _, m in ipairs((conf.storage or {}).mounts or {}) do
    network_mounts[#network_mounts + 1] = m
end
table.sort(network_mounts, function(a, b)
    return a.mountpoint < b.mountpoint or (a.mountpoint == b.mountpoint and a.source < b.source)
end)
for _, m in ipairs(network_mounts) do
    local options, seen = {}, {}
    for opt in (m.options or "defaults"):gmatch("[^,]+") do
        if opt ~= "" and not seen[opt] then
            options[#options + 1] = opt
            seen[opt] = true
        end
    end
    for _, opt in ipairs({ "_netdev", "nofail" }) do
        if not seen[opt] then
            options[#options + 1] = opt
            seen[opt] = true
        end
    end
    fstab[#fstab + 1] = table.concat(
        { m.source, m.mountpoint, m.type, table.concat(options, ","), 0, 0 }, "\t")
end

fstab[#fstab + 1] = table.concat(
    { "tmpfs", "/tmp", "tmpfs", tmpfs_options, 0, 0 }, "\t")
-- arch: the /usr view is the CURRENT generation's tree, bind-mounted (the
-- live farm shape is only the no-fstab fallback). Must be GENERATED here:
-- fstab is a managed write_file, so anything appended to the live file
-- (install_bootloader's safety net) is rewritten every apply, and an apply
-- that dies before the bootloader boots without the rw bind (odin
-- 2026-11-27: initrd-only bind is read-only, gnome-session aborted).
if conf.repos.base.type == "arch" then
    fstab[#fstab + 1] = table.concat(
        { "/kod/generation/current/usr", "/usr", "none", "bind", 0, 0 }, "\t")
end
act("write_file", { path = "/etc/fstab",
                    content = table.concat(fstab, "\n") .. "\n" })
act("write_file", { path = "/etc/hostname",
                    content = conf.system.host_name .. "\n" })

-- #94: /etc/hosts is managed: localhost baseline always, plus optional
-- system.host_entries (ip -> name list), sorted by IP for determinism.
local hosts = { "127.0.0.1 localhost", "::1 localhost" }
local host_ips = {}
for ip in pairs(conf.system.host_entries or {}) do
    host_ips[#host_ips + 1] = ip
end
table.sort(host_ips)
for _, ip in ipairs(host_ips) do
    hosts[#hosts + 1] = ip .. " " .. table.concat(conf.system.host_entries[ip], " ")
end
act("write_file", { path = "/etc/hosts",
                    content = table.concat(hosts, "\n") .. "\n" })

-- #94: optional os-release override; the distro file stays untouched
-- when neither field is declared. Declaring either replaces the WHOLE
-- file (VERSION_ID &c are not synthesized — add them via files if a
-- consumer needs them). Values are quoted with \" escaping.
if conf.system.os_pretty_name or conf.system.os_id then
    local function osq(s) return (s:gsub('(["\\])', '\\%1')) end
    local osrel = { 'NAME="' .. osq(conf.system.os_pretty_name or conf.system.os_id) .. '"' }
    if conf.system.os_id then
        osrel[#osrel + 1] = 'ID="' .. osq(conf.system.os_id) .. '"'
    end
    if conf.system.os_pretty_name then
        osrel[#osrel + 1] = 'PRETTY_NAME="' .. osq(conf.system.os_pretty_name) .. '"'
    end
    act("write_file", { path = "/etc/os-release",
                        content = table.concat(osrel, "\n") .. "\n" })
end

-- serial console: backend-owned inittab (alpine baselayout ships the
-- getty line COMMENTED OUT, so OpenRC boots fine but nothing ever reads
-- the serial line: silent boot ending with no login prompt).
if conf.system.serial_console then
    if backend.inittab then
        act("write_file", { path = "/etc/inittab", content = backend.inittab })
    elseif not backend.serial_console_unit then
        error("system.serial_console: backend '" .. backend.name ..
              "' has no serial getty support")
    end
    -- serial_console_unit backends get their enable_service below, in the
    -- services section (op rank: after activation, like any unit)
end

-- sudoers: Alpine's sudo ships the %wheel rule COMMENTED OUT (upstream
-- default) and an empty sudoers.d; enabling it is the admin's job on a
-- vanilla box. Our user model already uses wheel membership as admin,
-- so declare the policy as a managed drop-in (sudoers.d is @includedir
--ed by the stock sudoers).
act("write_file", { path = "/etc/sudoers.d/60-kodos-admin",
                    content = "# kodos: wheel members are administrators\n" ..
                              "%wheel ALL=(ALL:ALL) ALL\n" })

-- ====== 7b. managed files: the config's `files` section -> write_file ops ======
-- name -> {path, content, mode?}; sorted by name for determinism. This is how
-- a config ships files no package owns (Task 13: the machine's own
-- /etc/kodos/config.lua + secrets sidecar, so `kodos apply` has its config
-- ON DISK — the toolchain is embedded in the binary, the config is not).
if conf.files then
    local fnames = {}
    for n in pairs(conf.files) do fnames[#fnames + 1] = n end
    table.sort(fnames)
    for _, n in ipairs(fnames) do
        local f = conf.files[n]
        local a = { path = f.path, content = f.content }
        if f.src then
            -- src variant: ship the host file's bytes as base64 (the JSON
            -- IR transport is text-only); the executor decodes on write
            local p = file_src_provenance[n] or f.src
            local h = io.open(p, "rb")
            if not h then
                io.stderr:write("ERROR: files." .. n .. ".src: cannot read " .. p .. "\n")
                os.exit(1)
            end
            a.content = b64.encode(h:read("*a"))
            h:close()
            a.encoding = "base64"
        end
        if f.mode then a.mode = f.mode end
        act("write_file", a)
    end
end

-- backend auto-files: machine-id. Only when the config declared no
-- /etc/machine-id, so a config-provided (fixed or per-host) id always wins.
if backend.auto_machine_id then
    local declared = false
    if conf.files then
        for _, f in pairs(conf.files) do
            if f.path == "/etc/machine-id" then declared = true end
        end
    end
    if not declared then
        act("write_file", { path = "/etc/machine-id", mode = "0444",
                            content = "{MACHINE_ID}\n" })
    end
end

-- ====== 8. packages: one deduped install set, sorted for determinism ======
-- (versions come from the lockfile / generation-N.json, see lockfile.lua;
-- the executor installs EXACTLY those versions of these names)
local plan = resolve.service_plan(conf, backend)
local hplan = resolve.home_service_plan(conf, backend)
local all, dropped = resolve.install_set(conf, backend)

-- Add desktop extra packages to the install set
-- (display_manager's mapped package now enters via resolve.install_set,
-- shared with lockfile.lua so pins and requests stay identical)
if conf.desktop then
    for desktop_name, desktop_cfg in pairs(conf.desktop.desktops or {}) do
        if desktop_cfg.enable and desktop_cfg.extra_packages then
            for _, pkg in ipairs(desktop_cfg.extra_packages) do
                if pkg.repo == "base" and pkg.name then
                    local seen = {}
                    for _, n in ipairs(all) do seen[n] = true end
                    if not seen[pkg.name] then
                        all[#all + 1] = pkg.name
                    end
                end
            end
        end
    end
    table.sort(all)
end

-- ====== AUR packages (Arch only; user-level) ======
-- makepkg runs in the live chroot as the builder user, so the toolchain
-- (fakeroot + git, resolve.aur_toolchain) joins the mirror closure before
-- install_aur_packages executes; install_set locks the very same names.
local aur_pkgs = resolve.aur_packages(conf, backend)
if #aur_pkgs > 0 then
    if not conf.repos.aur then
        error("AUR packages declared but repos.aur not configured")
    end
    local seen = {}
    for _, n in ipairs(all) do seen[n] = true end
    for _, t in ipairs(resolve.aur_toolchain(conf, backend)) do
        if not seen[t] then all[#all + 1] = t end
    end
    table.sort(all)
end

act("install_packages", { names = all })

if #aur_pkgs > 0 then
    act("install_aur_packages", {
        helper = conf.repos.aur.helper,
        names  = aur_pkgs,
        users  = resolve.aur_users(conf, backend),
    })
end

-- #105: user-vouched sha256-pinned binaries. The stanza IS the lock; the
-- executor verifies the sha itself. ~/ is absolutized here so the executor
-- never has to guess a base directory (validation already restricted src to
-- https:// | / | ~/).
if conf.artifacts and #conf.artifacts > 0 then
    local home = os.getenv("HOME") or ""
    local arts = {}
    for i, a in ipairs(conf.artifacts) do
        local b = { name = a.name, src = a.src, sha256 = a.sha256 }
        if a.version then b.version = a.version end
        if a.path then b.path = a.path end
        if a.git then b.git = a.git end
        if b.src and b.src:sub(1, 2) == "~/" then b.src = home .. b.src:sub(2) end
        arts[i] = b
    end
    act("install_artifacts", { artifacts = arts })
end

-- ====== flatpak validation (emission happens after activate+create_user;
-- app ids are Flathub-native: no backend mapping involved) ======
local fp = resolve.flatpak_plan(conf)
if (#fp.system > 0 or #fp.users > 0) and not fp.remote then
    error("flatpak packages declared but repos.flatpak is missing")
end
if fp.remote and fp.remote.type ~= "flatpak" then
    error("repos.flatpak.type must be 'flatpak', got '" .. fp.remote.type .. "'")
end

-- ====== 11-16. system settings + service settings ======
if conf.system.locale then
    local locales = { conf.system.locale.default }
    if conf.system.locale.extra then
        for _, loc in ipairs(conf.system.locale.extra) do
            table.insert(locales, loc)
        end
    end
    
    -- Validate locale.extra against backend whitelist (if present)
    if conf.system.locale.extra and backend.locale_whitelist then
        for _, locale in ipairs(conf.system.locale.extra) do
            local found = false
            for _, supported in ipairs(backend.locale_whitelist) do
                if locale == supported then found = true; break end
            end
            if not found then
                error("locale.extra: unsupported locale '" .. locale .. "' on " .. backend.name)
            end
        end
    end
    
    act("configure_locale", { default = conf.system.locale.default, extra = conf.system.locale.extra })
end
if conf.system.keyboard_layout then
    act("configure_keyboard", {
        layout = conf.system.keyboard_layout.layout,
        console_keymap = conf.system.console_keymap,
    })
end
if conf.system.timezone then
    act("configure_timezone", { timezone = conf.system.timezone })
end
local kern = conf.boot.kernel or {}
if kern.modules then act("load_kernel_modules", { modules = kern.modules }) end
if kern.arguments then act("set_kernel_arguments", { arguments = kern.arguments }) end
for _, s in ipairs(plan) do
    if s.settings then
        act("configure_service", { name = s.name, settings = s.settings,
                                   settings_file = s.settings_file,
                                   packages = s.packages })
    end
end

-- ====== networking: connection profiles. psk is a SECRET REFERENCE
-- ({secret="dotted.key"}); raw values can never appear here -- the
-- executor resolves refs from its out-of-band secrets store ======
local nets = {}
for sname, srv in pairs(conf.services or {}) do
    if srv.enable and srv.connections then
        for cname, c in pairs(srv.connections) do
            nets[#nets + 1] = { service = sname, name = cname, type = c.type,
                                ssid = c.ssid, psk = c.psk,
                                ipv4 = c.ipv4, ipv6 = c.ipv6, match = c.match }
        end
    end
end
table.sort(nets, function(a, b)
    return a.service < b.service
        or (a.service == b.service and a.name < b.name)
end)
if #nets > 0 then act("configure_network", { connections = nets }) end

-- ====== 18-19. generation + activation (users/services run INSIDE the chroot:
-- busybox + init.d scripts only exist once the generation is activated,
-- so this must precede them) ======
act("create_generation", { packages = all, root = conf.generations.root,
                           generations_keep = conf.generations.keep or 5 })
act("activate_generation", { root = conf.generations.root })

-- users (dict keyed by username; emit sorted for determinism)
for _, n in ipairs(resolve.user_names(conf)) do
    local u = conf.users[n]
    act("create_user", {
        user = n, name = u.name, group = u.group,
        supplementary_groups = u.supplementary_groups,
        home_directory = u.home_directory, shell = u.shell,
        create_home = u.create_home,
    })
end

-- services + home services, then bootloader last (fstab + kernel args
-- are in place by then)
for _, s in ipairs(plan) do
    if s.unit then
        act("enable_service", { name = s.name, unit = s.unit,
                                runlevel = s.runlevel })
    end
    for _, x in ipairs(s.extra or {}) do
        act("enable_service", { name = s.name, unit = x.unit,
                                runlevel = x.runlevel })
    end
end
if conf.system.serial_console and backend.serial_console_unit then
    act("enable_service", { name = "serial-console",
                            unit = backend.serial_console_unit,
                            runlevel = "getty" })
end
if backend.vt_console_unit then
    act("enable_service", { name = "vt-console",
                            unit = backend.vt_console_unit,
                            runlevel = "getty" })
end

-- Desktop display manager service enable
if conf.desktop and conf.desktop.display_manager then
    local display_manager = conf.desktop.display_manager
    local display_svc = backend.map and backend.map[display_manager] or display_manager
    
    -- Enable display manager service
    if display_svc and display_svc ~= false then
        act("enable_service", {
            name = display_svc,
            unit = display_svc,
            runlevel = "default"
        })
    end
end

for _, s in ipairs(hplan) do
    act("enable_home_service", { user = s.user, name = s.name,
                                 mechanism = s.mechanism, packages = s.packages,
                                 settings = s.settings })
end

-- ====== flatpak install (AFTER activate_generation + create_user on
-- purpose: the flatpak binary only exists in the live /usr once the new
-- generation is activated, and user-scope needs the account to exist.
-- Apps are STATE under /var/lib/flatpak + ~/.local/share/flatpak: they
-- are not generation content, so rollback never touches them and the
-- lockfile keeps them floating (Flathub is the version authority).) ======
if fp.remote then
    local fusers = {}
    for _, scope in ipairs(fp.users) do fusers[#fusers + 1] = scope.user end
    act("configure_flatpak_remote", { name = fp.remote.name, url = fp.remote.url,
                                      users = fusers })
end
if #fp.system > 0 then
    act("install_flatpak", { remote = fp.remote.name, ids = fp.system })
end
for _, scope in ipairs(fp.users) do
    act("install_flatpak", { remote = fp.remote.name, user = scope.user, ids = scope.ids })
end

local bl = conf.boot.bootloader
act("install_bootloader", { type = bl.type, efi = bl.efi, timeout = bl.timeout })

-- ====== emit JSON (deterministic: json.lua sorts dict keys) ======
if #dropped > 0 then
    io.stderr:write("dropped by backend: " .. table.concat(dropped, ", ") .. "\n")
end
print(json.encode({ schema_version = 1, distro = backend.name, actions = actions }))
