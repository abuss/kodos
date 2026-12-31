-- validate.lua — schema validation for the eszkoz dialect.
-- Runs on the MERGED config before anything generates: typo'd sections,
-- unknown keys, wrong types and missing required fields become errors
-- here, not silently-wrong actions downstream.
-- Pure schema: backend knowledge (package existence, units, locale sets,
-- kernel variants, escape hatches) stays in check-packages.lua.
local resolve = require("resolve")
local is_array = resolve.is_array
local M = {}

local function check(v, spec, path, errs)
    local function err(msg) errs[#errs + 1] = path .. ": " .. msg end

    if type(spec) == "string" then
        if spec == "any" then
            return
        elseif spec == "tagged" then
            if type(v) ~= "table" then
                err("expected tagged package {repo=..., name=...}, got " .. type(v))
            elseif type(v.name) ~= "string" or v.name == "" then
                err("tagged package entry needs a name")
            elseif type(v.repo) ~= "string" or v.repo == "" then
                err("tagged package entry needs a repo")
            elseif v.version ~= nil and type(v.version) ~= "string" then
                err("tagged package version must be a string")
            end
        elseif spec == "str_or_false" then
            if type(v) ~= "string" and v ~= false then
                err("expected string or false, got " .. type(v))
            end
        else
            local want = { string = "string", bool = "boolean", number = "number" }
            if type(v) ~= want[spec] then
                err("expected " .. spec .. ", got " .. type(v))
            end
        end
        return
    end

    if spec.optional then check(v, spec.optional, path, errs) return end

    if spec.enum then
        if type(v) ~= "string" then
            err("expected string, got " .. type(v))
        else
            for _, e in ipairs(spec.enum) do
                if v == e then return end
            end
            err("must be one of: " .. table.concat(spec.enum, ", "))
        end
    elseif spec.record then
        if type(v) ~= "table" or is_array(v) then
            err("expected dict, got " .. (type(v) ~= "table" and type(v) or "list"))
            return
        end
        for k, fs in pairs(spec.record) do
            if v[k] == nil then
                if not (type(fs) == "table" and fs.optional) then
                    errs[#errs + 1] = path .. "." .. k .. ": missing required field"
                end
            else
                check(v[k], fs, path .. "." .. k, errs)
            end
        end
        for k in pairs(v) do
            if spec.record[k] == nil then
                if spec.extra == "scalar" then
                    local t = type(v[k])
                    if t ~= "string" and t ~= "number" and t ~= "boolean" then
                        errs[#errs + 1] = path .. "." .. k
                            .. ": service settings values must be scalar"
                    end
                else
                    errs[#errs + 1] = path .. "." .. k .. ": unknown key (typo?)"
                end
            end
        end
    elseif spec.dict_of then
        if type(v) ~= "table" or is_array(v) then
            err("expected dict, got " .. (type(v) ~= "table" and type(v) or "list"))
            return
        end
        for k, val in pairs(v) do
            check(val, spec.dict_of, path .. "." .. k, errs)
        end
    elseif spec.array_of then
        if not is_array(v) then
            err("expected list, got " .. (type(v) ~= "table" and type(v) or "dict"))
            return
        end
        for i, val in ipairs(v) do
            check(val, spec.array_of, path .. "[" .. i .. "]", errs)
        end
    end
end

-- ====== the schema of the dialect ======
local strlist = { array_of = "string" }
local tagged_list = { array_of = "tagged" }
-- one address family (ipv4/ipv6) of a connection: NM keyfile method=manual.
-- gateway is per-family (NM stores it under the family section); domains
-- become dns-search. Lists render semicolon-joined in the keyfile.
local ip_spec = { record = {
    addresses = strlist,
    gateway = { optional = "string" },
    dns = { optional = strlist },
    domains = { optional = strlist },
} }

-- fetch entries: repos downloaded to ~/.kodos/fetch/<name> before user file
-- staging; files entries then reference them with the fetch: prefix (link
-- kind or src). git is the only transport (archive+sha when someone needs it).
local fetch_spec = { record = {
    type = { enum = { "git" } },
    url = "string",
    ref = { optional = "string" },   -- branch name; existing clones keep their branch
} }

-- system services: enable required (NixOS-style); connections is the
-- networking section (see conn_spec); anything not a known key is a
-- settings value and must be scalar (the settings writer's problem).
-- Honest limit: a typo'd settings key (enabkle=true) is
-- indistinguishable from a real settings key at schema level -- catching
-- that needs per-service settings knowledge, which lives in the backend.
local service_spec = {
    record = {
        enable = "bool",
        packages = { optional = tagged_list },
        service_name = { optional = "str_or_false" },
        connections = { optional = { dict_of = { record = {
            type = { enum = { "wifi", "ethernet" } },
            ssid = { optional = "string" },
            -- psk MUST be a secret reference: a literal string fails this
            -- check, so raw secrets can never enter config or the IR.
            psk = { optional = { record = { secret = "string" } } },
            -- static addressing (#94): block presence switches NM from
            -- DHCP (method=auto) to manual; addresses is required inside
            -- the block so method=manual can never be a silent no-op.
            ipv4 = { optional = ip_spec },
            ipv6 = { optional = ip_spec },
            -- device binding: interface name, or MAC via the type section
            match = { optional = { record = {
                name = { optional = "string" },
                mac = { optional = "string" },
            } } },
        } } } },
    },
    extra = "scalar",
}

M.schema = {
    record = {
        repos = { record = {
            base = { record = {
                type = { enum = { "apk", "arch", "deb" } },
                mirror = "string",
                branches = { optional = strlist },
                suite = { optional = "string" },
                components = { optional = strlist },
            } },
            flatpak = { optional = { record = {
                type = { enum = { "flatpak" } },
                name = "string", url = "string",
            } } },
            aur = { optional = { record = {
                type = { enum = { "aur" } },
                helper = "string"
            } } },
        } },

        -- optional local file:// repos; keyed by repo name, each entry {url=...}.
        -- Same dict_of override semantics as all other sections: a later layer
        -- with the same repo name overwrites the earlier entry (last-write-wins).
        repositories = { optional = { dict_of = { record = { url = "string", src = { optional = "string" } } } } },

        boot = { record = {
            bootloader = { record = {
                type = "string", efi = "bool", timeout = "number",
            } },
            kernel = { optional = { record = {
                variant = { optional = "string" },
                modules = { optional = strlist },
                arguments = { optional = strlist },
            } } },
        } },

        storage = { record = {
            devices = { dict_of = { record = {
                device = "string", type = "string",
                efi = { optional = "bool" },
                partitions = { array_of = { record = {
                    name = "string", size = "string", type = "string",
                    filesystem = "string",
                    mountpoint = { optional = "string" },
                    options = { optional = "string" },
                    check = { optional = "bool" },
                    -- btrfs (spike #35): subvol = the subvolume this partition
                    -- entry itself mounts from; subvolumes = additional mounts
                    -- of the same partition, each from a named subvolume.
                    subvol = { optional = "string" },
                    subvolumes = { optional = { array_of = { record = {
                        name = "string", mountpoint = "string",
                        options = { optional = "string" },
                        check = { optional = "bool" },
                    } } } },
                } } },
            } } },
            mounts = { optional = { array_of = { record = {
                source = "string",
                type = { enum = { "nfs", "cifs" } },
                mountpoint = "string",
                options = { optional = "string" },
            } } } },
        } },

        generations = { record = {
            storage = "string", root = "string", keep = { optional = "number" },
        } },

        system = { record = {
            host_name = "string",
            locale = { record = {
                default = "string",
                extra = { optional = strlist },
            } },
            timezone = { optional = "string" },
            keyboard_layout = { optional = { record = { layout = "string" } } },
            console_keymap = { optional = "string" },
            serial_console = { optional = "bool" },
            -- #94: managed /etc/hosts extras (ip -> names) and an optional
            -- os-release override; unset fields leave distro defaults alone.
            host_entries = { optional = { dict_of = strlist } },
            os_pretty_name = { optional = "string" },
            os_id = { optional = "string" },
        } },

        services = { optional = { dict_of = service_spec } },

        users = { optional = { dict_of = { record = {
            name = "string", group = "string",
            supplementary_groups = { optional = strlist },
            home_directory = { optional = "string" },
            shell = { optional = "string" },
            create_home = { optional = "bool" },
            no_password = { optional = "bool" },
            environment = { optional = { record = {
                -- AUR packages: {repo="aur", name="pkg"} supported in user environment only.
                -- System-level AUR support TBD (requires backend-specific tooling).
                packages = { optional = tagged_list },
                config = { optional = "any" },   -- free-form per-writer
                dotfiles = { optional = "any" },
                fetch = { optional = { dict_of = fetch_spec } },
                -- home-layer files seed (consumed by userconf): $HOME-relative
                -- paths only; the guards run below via validateUser
                files = { optional = { dict_of = { record = {
                    path = "string",
                    content = { optional = "string" },
                    src = { optional = "string" },
                    link = { optional = "string" },
                    mode = { optional = "string" },
                } } } },
                services = { optional = { dict_of = { record = {
                    enable = "bool",
                    packages = { optional = tagged_list },
                    settings = { optional = "any" },
                } } } },
            } } },
        } } } },

        -- top-level packages: FLAT tagged list (all-packages.lua keeps
        -- authoring categories internally and exports the flat .all)
        packages = { optional = tagged_list },

        -- managed single-file writes: name -> {path, content|src, mode?}.
        -- Emitted as generic write_file ops (IR #6); mode is an OCTAL STRING
        -- ("0600"), absent = the executor's default 0644. src names a host
        -- file (relative to the declaring layer): the generator reads it and
        -- ships the bytes base64, so binary payloads survive the IR.
        files = { optional = { dict_of = { record = {
            path = "string",
            content = { optional = "string" },
            src = { optional = "string" },
            mode = { optional = "string" },
        } } } },

        -- #105: user-vouched sha256-pinned binaries (local path or URL).
        -- #104: src XOR git; with git, tag XOR sha pairing and the
        -- sha-when-src rules are cross-checked in M.validate (check_artifacts).
        artifacts = { optional = { array_of = { record = {
            name = "string",
            src = { optional = "string" },
            sha256 = { optional = "string" },
            version = { optional = "string" },
            into = { optional = "string" },
            path = { optional = "string" },
            git = { optional = { record = {
                repo = "string", asset = "string",
                tag = { optional = "string" },
            } } },
        } } } },

        -- optional desktop configuration: display manager and enabled desktops
        desktop = { optional = { record = {
            display_manager = "string",  -- e.g. "gdm", "sddm", "lightdm", "cosmic-greeter"
            desktops = { optional = { dict_of = { record = {
                enable = "bool",
                extra_packages = { optional = tagged_list },
            } } } },
        } } },
    },
}

-- returns a list of error strings (empty = config is schema-valid)
-- #105 artifacts: shapes a record cannot express + name collisions. Shared
-- by the system schema (M.validate) and the user profile (validateUser):
-- both merge artifacts and packages into ONE pin map, so a shared name
-- would silently drop one — refuse the config instead.
local function check_artifacts(arts, pkg_names, prefix, errs)
    local seen = {}
    for i, a in ipairs(arts or {}) do
        if type(a) == "table" then
            local ap = prefix .. "[" .. i .. "]"
            if type(a.sha256) == "string"
               and not (#a.sha256 == 64 and a.sha256:match("^[0-9a-f]+$")) then
                errs[#errs + 1] = ap .. ".sha256: must be 64 lowercase hex chars"
            end
            if type(a.src) == "string"
               and not (a.src:match("^https://") or a.src:match("^/") or a.src:match("^~/")) then
                errs[#errs + 1] = ap .. ".src: must be an https:// URL, an absolute path, "
                    .. "or ~/... (got " .. a.src .. ")"
            end
            if a.into ~= nil and a.into ~= "bin" then
                errs[#errs + 1] = ap .. '.into: only "bin" is supported (got ' .. tostring(a.into) .. ")"
            end
            -- #104: exactly one of src/git; with git, tag and sha256
            -- must pair (pinned) or both stay absent (opt-in latest); a plain
            -- src entry still requires its sha (the pin IS the version).
            local has_src, has_git = type(a.src) == "string", type(a.git) == "table"
            if has_src == has_git then
                errs[#errs + 1] = ap .. ": exactly one of src or git is required"
            elseif has_git then
                if (a.git.tag ~= nil) ~= (a.sha256 ~= nil) then
                    errs[#errs + 1] = ap .. ".sha256: tag and sha256 must both be present "
                        .. "(pinned) or both absent (opt-in latest)"
                end
                -- the host is named explicitly in git.repo; only github: exists for now
                if type(a.git.repo) == "string" then
                    local scheme = a.git.repo:match("^([%a%w_-]+):")
                    if not scheme then
                        errs[#errs + 1] = ap .. ".git.repo: missing host prefix (use github:owner/repo)"
                    elseif scheme ~= "github" then
                        errs[#errs + 1] = ap .. ".git.repo: unsupported host '" .. scheme
                            .. "': only github for now"
                    end
                end
            elseif type(a.sha256) ~= "string" then
                errs[#errs + 1] = ap .. ".sha256: missing required field"
            end
            if type(a.name) == "string" then
                if seen[a.name] then
                    errs[#errs + 1] = ap .. ".name: duplicate artifact name '" .. a.name .. "'"
                end
                seen[a.name] = true
                if pkg_names[a.name] then
                    errs[#errs + 1] = ap .. ".name: artifact '" .. a.name
                        .. "' collides with a package name (both would be pins in one map)"
                end
            end
        end
    end
end

function M.validateUser(env)
    local repo_spec = { record = {
        type = { enum = { "apk", "arch" } },
        mirror = "string",
        branches = { optional = strlist },
        src = { optional = "string" },
    } }
    local file_spec = { record = {
        path = "string",
        content = { optional = "string" },
        src = { optional = "string" },
        link = { optional = "string" },
        mode = { optional = "string" },
    } }
    local schema = { record = {
        packages = { optional = tagged_list },
        files = { optional = { dict_of = file_spec } },
        repos = { optional = { dict_of = repo_spec } },
        config = { optional = "any" },   -- namespaces checked by settings dispatch
        fetch = { optional = { dict_of = fetch_spec } },
        artifacts = { optional = { array_of = { record = {
            name = "string",
            src = { optional = "string" },
            sha256 = { optional = "string" },
            version = { optional = "string" },
            into = { optional = "string" },
            path = { optional = "string" },
            git = { optional = { record = {
                repo = "string", asset = "string",
                tag = { optional = "string" },
            } } },
        } } } },
    } }
    local errs = {}
    check(env, schema, "$", errs)

    -- #105 artifacts cross-guards (see check_artifacts)
    local upk = {}
    for _, p in ipairs(env.packages or {}) do
        if type(p) == "table" and type(p.name) == "string" then upk[p.name] = true end
    end
    check_artifacts(env.artifacts, upk, "$.artifacts", errs)

    -- fetch names become directory components under ~/.kodos/fetch, so they
    -- must stay simple single-path-segment names
    for name in pairs(env.fetch or {}) do
        if not tostring(name):match("^[A-Za-z0-9][A-Za-z0-9._-]*$") then
            errs[#errs + 1] = "$.fetch." .. name .. ": name must be a simple directory name"
        end
    end

    for name, f in pairs(env.files or {}) do
        if type(f) == "table" and type(f.path) == "string" then
            local kinds = 0
            for _, k in ipairs({ "content", "src", "link" }) do
                if f[k] ~= nil then kinds = kinds + 1 end
            end
            if kinds ~= 1 then
                errs[#errs + 1] = "$.files." .. name
                    .. ": must set exactly one of content, src or link"
            end
            -- fetch: references (link kind always, src optionally) must name
            -- a declared fetch entry; the Go side resolves them at staging
            local function check_ref(key)
                local value = f[key]
                if type(value) ~= "string" then return end
                local ref, rest = value:match("^fetch:([^/]+)/(.+)$")
                if key == "link" and not ref then
                    errs[#errs + 1] = "$.files." .. name .. "." .. key
                        .. ": must be a fetch: reference (fetch:<name>/<path>)"
                elseif ref and not (env.fetch or {})[ref] then
                    errs[#errs + 1] = "$.files." .. name .. "." .. key
                        .. ": references undeclared fetch: " .. ref
                end
            end
            check_ref("link")
            check_ref("src")
            local path = f.path
            local escaped = path:sub(1, 1) == "/"
            for segment in path:gmatch("[^/]+") do
                if segment == ".." then escaped = true end
            end
            if escaped then
                errs[#errs + 1] = "$.files." .. name .. ".path: must stay inside $HOME"
            elseif path == "" then
                errs[#errs + 1] = "$.files." .. name .. ".path: must not be empty"
            elseif path == ".local/usr" or path:sub(1, 11) == ".local/usr/"
                or path == ".kodos" or path:sub(1, 7) == ".kodos/" then
                errs[#errs + 1] = "$.files." .. name
                    .. ".path: reserved for kodos user apply (would clobber the profile itself)"
            end
        end
    end
    return errs
end

function M.validate(conf)
    local errs = {}
    check(conf, M.schema, "$", errs)
    -- deb: suite is required (fail-closed at validation, not at fetch time);
    -- components stay optional — generate.lua defaults them from the backend
    if conf.repos and conf.repos.base and conf.repos.base.type == "deb"
        and not conf.repos.base.suite then
        errs[#errs + 1] = "$.repos.base.suite: required when repos.base.type is \"deb\""
    end
    local storage = conf.storage
    local remote_mounts = type(storage) == "table" and storage.mounts or nil
    if type(remote_mounts) == "table" and is_array(remote_mounts) then
        for i, m in ipairs(remote_mounts) do
            local path = "$.storage.mounts[" .. i .. "]"
            if type(m) == "table" then
                if type(m.source) == "string" and (m.source == "" or m.source:find("[%s]")) then
                    errs[#errs + 1] = path .. ".source: must not be empty or contain whitespace"
                end
                if type(m.mountpoint) == "string" and not m.mountpoint:match("^/") then
                    errs[#errs + 1] = path .. ".mountpoint: must be an absolute path"
                elseif type(m.mountpoint) == "string" and m.mountpoint:find("[%s]") then
                    errs[#errs + 1] = path .. ".mountpoint: must not contain whitespace"
                end
                if type(m.options) == "string" and m.options:find("[%s]") then
                    errs[#errs + 1] = path .. ".options: must not contain whitespace"
                end
            end
        end
    end
    -- cross-field rules the shape checker cannot express
    -- #94: connections converge to NM keyfiles nobody reads unless the
    -- service is the backend's networkmanager and actually enabled; catch
    -- both silent-drop shapes here instead of at boot.
    for sname, srv in pairs(conf.services or {}) do
        if type(srv) == "table" and srv.connections and next(srv.connections) then
            if sname ~= "networkmanager" then
                errs[#errs + 1] = "$.services." .. sname
                    .. ": connections are only supported on the networkmanager service"
            elseif not srv.enable then
                errs[#errs + 1] = "$.services." .. sname
                    .. ": connections declared but the service is not enabled (enable = true)"
            end
            for cname, c in pairs(srv.connections) do
                -- method=manual with zero addresses is a no-op profile NM
                -- accepts silently: require at least one address per block.
                for _, fam in ipairs({ "ipv4", "ipv6" }) do
                    local blk = c[fam]
                    if type(blk) == "table"
                       and type(blk.addresses) == "table" and #blk.addresses < 1 then
                        errs[#errs + 1] = "$.services." .. sname .. ".connections."
                            .. cname .. "." .. fam
                            .. ": must have at least one address (method=manual with zero addresses is a silent no-op)"
                    end
                end
                -- a malformed MAC renders a keyfile NM rejects at load
                -- (silent profile drop); pin the hh:..:hh notation here.
                if type(c.match) == "table" and c.match.mac ~= nil
                   and not tostring(c.match.mac):match("^%x%x:%x%x:%x%x:%x%x:%x%x:%x%x$") then
                    errs[#errs + 1] = "$.services." .. sname .. ".connections." .. cname
                        .. ": mac must be hh:mm:ss:mm:ss:ss:ss notation (got "
                        .. tostring(c.match.mac) .. ")"
                end
            end
        end
    end
    for rname, r in pairs(conf.repositories or {}) do
        -- a repo literally named github/artifact would steal package
        -- pins past the badge-based collision guard in install_artifacts
        if rname == "artifact" or rname == "github" then
            errs[#errs + 1] = "$.repositories." .. rname
                .. ": repo name is reserved for artifact provenance badges"
        end
        if type(r) == "table" and type(r.url) == "string"
           and not r.url:match("^file:///") then
            errs[#errs + 1] = "$.repositories." .. rname
                .. ": url must start with file:/// (got " .. r.url .. ")"
        end
    end
    -- tagged package repo values must name a known repo key
    local known_repos = { base = true, flatpak = true, aur = true }
    for rname in pairs(conf.repositories or {}) do known_repos[rname] = true end
    local function walk_tagged(t, path)
        if type(t) ~= "table" then return end
        if t.repo and t.name then
            if not known_repos[t.repo] then
                errs[#errs + 1] = path .. ": unknown repo '" .. tostring(t.repo)
                    .. "' (must be base, flatpak, or a key of repositories)"
            end
        else
            for k, v in pairs(t) do walk_tagged(v, path .. "." .. k) end
        end
    end
    walk_tagged(conf.packages or {}, "$.packages")
    -- #105 artifacts cross-guards (see check_artifacts)
    local pkg_names = {}
    for _, p in ipairs(conf.packages or {}) do
        if type(p) == "table" and type(p.name) == "string" then pkg_names[p.name] = true end
    end
    check_artifacts(conf.artifacts, pkg_names, "$.artifacts", errs)
    -- generations.keep must be >= 1 if present
    if conf.generations and type(conf.generations.keep) == "number" then
        if conf.generations.keep < 1 then
            errs[#errs + 1] = "$.generations.keep: must be >= 1 (got " .. conf.generations.keep .. ")"
        end
    end
    -- files entries: write_file paths are target-root-absolute (IR.md), and a
    -- mode the executor cannot parse would abort a live stream at exec time
    for fname, f in pairs(conf.files or {}) do
        if type(f) == "table" then
            if type(f.path) == "string" and f.path:sub(1, 1) ~= "/" then
                errs[#errs + 1] = "$.files." .. fname
                    .. ": path must be absolute (got " .. f.path .. ")"
            end
            if f.mode ~= nil and not tostring(f.mode):match("^0?[0-7][0-7][0-7][0-7]?$") then
                errs[#errs + 1] = "$.files." .. fname
                    .. ': mode must be an octal string, e.g. "0600" (got '
                    .. tostring(f.mode) .. ")"
            end
            if (f.content == nil) == (f.src == nil) then
                errs[#errs + 1] = "$.files." .. fname
                    .. ": must set exactly one of content or src"
            end
        end
    end
    for uname, u in pairs(conf.users or {}) do
        walk_tagged((u.environment or {}).packages or {}, "$.users." .. uname .. ".environment.packages")
        for sname, s in pairs((u.environment or {}).services or {}) do
            walk_tagged((s.packages or {}), "$.users." .. uname .. ".environment.services." .. sname .. ".packages")
        end
        -- home-layer file seeds carry the user-config guards ($HOME-relative,
        -- no escape, reserved paths, content XOR src): reuse validateUser and
        -- re-root its error paths at the user entry
        local uenv = u.environment or {}
        if uenv.files or uenv.fetch then
            for _, e in ipairs(M.validateUser({ files = uenv.files, fetch = uenv.fetch })) do
                errs[#errs + 1] = "$.users." .. uname .. ".environment." .. e:sub(3)
            end
        end
    end
    for sname, s in pairs(conf.services or {}) do
        if type(s) == "table" then
            walk_tagged(s.packages or {}, "$.services." .. sname .. ".packages")
            for cname, c in pairs(s.connections or {}) do
                if type(c) == "table" and c.type == "wifi"
                   and not (type(c.psk) == "table" and c.psk.secret) then
                    errs[#errs + 1] = "$.services." .. sname .. ".connections."
                        .. cname .. ": wifi needs psk = { secret = \"key.ref\" }"
                end
            end
        end
    end
    return errs
end

return M
