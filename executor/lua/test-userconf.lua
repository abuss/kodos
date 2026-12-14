-- test-userconf.lua — user environment merge and schema contract.
local dir = "/tmp/opencode/kodos-userconf-test"
os.execute("mkdir -p " .. dir)

local seq = 0
local function fixture(body)
    seq = seq + 1
    local path = dir .. "/fixture-" .. seq .. ".lua"
    local f = assert(io.open(path, "w"))
    f:write("return ")
    f:write(body)
    f:write("\n")
    f:close()
    return path
end

local json = require("json")
local function run(system_body, user_body, username, system_repos)
    local system = fixture(system_body or "{}")
    local user = ""
    if user_body ~= nil then user = fixture(user_body) end
    return kodos_run("userconf.lua", system, user, username or "alice", system_repos or "[]")
end

local function must_fail(system_body, user_body, wanted, system_repos)
    local system = fixture(system_body or "{}")
    local user = ""
    if user_body ~= nil then user = fixture(user_body) end
    local ok, err = pcall(kodos_run, "userconf.lua", system, user, "alice", system_repos or "[]")
    assert(not ok, "expected userconf failure: " .. wanted)
    local actual = tostring(err)
    actual = actual:match("exit:%d+%s*\n([^\n]+)") or actual
    actual = actual:match("^%s*(.-)%s*$")
    assert(actual == wanted,
        "wrong error; wanted '" .. wanted .. "', got: '" .. actual .. "'")
end

local out = run([[{
  users = { alice = { environment = {
    packages = { { repo = "base", name = "seed" } },
    files = { bashrc = { path = ".bashrc", content = "seed\n" } },
    repos = { extra = { type = "apk", mirror = "https://seed" } }
  } } }
}]])
assert(out:find('"name": "seed"', 1, true), "seed-only environment not used")
assert(out:find('"path": ".bashrc"', 1, true), "seed files not used")
assert(out:find('"name": "extra"', 1, true), "seed repos not used")

out = run("{}", [[{
  packages = { { repo = "base", name = "user-only" } },
  files = { git = { path = ".gitconfig", content = "x", mode = "0600" } },
  repos = { mine = { type = "arch", mirror = "https://mine", branches = { "core" }, src = "/tmp/mine" } }
}]])
assert(out:find('"name": "user-only"', 1, true), "user-only packages not used")
assert(out:find('"mode": "0600"', 1, true), "user-only files not used")
assert(out:find('"src": "/tmp/mine"', 1, true), "user-only repos not used")

out = run([[{
  users = { alice = { environment = {
    packages = { { repo = "base", name = "seed-one" }, { repo = "base", name = "dup" } },
    files = { shared = { path = ".old", content = "old" }, kept = { path = ".kept", content = "seed" } }
  } } }
}]], [[{
  packages = { { repo = "base", name = "dup", version = "9" }, { repo = "base", name = "added" } },
  files = { shared = { path = ".new", content = "new" }, added = { path = ".added", content = "user" } }
}]])
assert(out:find('"name": "seed-one"', 1, true), "seed packages dropped: packages must merge additively")
assert(out:find('"name": "added"', 1, true), "user packages missing from merged list")
local _, dup_count = out:gsub('"name": "dup"', "")
assert(dup_count == 1, "name collision not deduped (found " .. dup_count .. " dup entries)")
assert(out:find('"version": "9"', 1, true), "user entry did not win the name collision")
assert(out:find('"path": ".new"', 1, true) and out:find('"path": ".kept"', 1, true)
    and out:find('"path": ".added"', 1, true), "files were not merged per key")

-- files src: binary payloads (face/background) travel base64-encoded, on
-- BOTH sides; src resolves relative to the declaring config file's dir
local bh = assert(io.open(dir .. "/blob.bin", "wb"))
bh:write("\1\2\255")
bh:close()
out = run([[{ users = { alice = { environment = {
    files = { seedface = { path = ".face", src = "blob.bin" } } } } } }]],
    [[{ files = { wall = { path = ".config/background", src = "blob.bin" } } }]])
assert(out:find('"content": "AQL/"', 1, true), "files src not base64-encoded")
assert(out:find('"encoding": "base64"', 1, true), "base64 encoding tag not emitted")

must_fail("{}", [[{ files = { bad = { path = ".x", content = "y", src = "blob.bin" } } }]],
    "SCHEMA ERROR: $.files.bad: must set exactly one of content, src or link")
assert(not out:find('"path": ".old"', 1, true), "user file did not replace colliding seed file")

must_fail("{}", [[{ repos = { base = { type = "apk", mirror = "https://user" } } }]],
    "USER ERROR: repos are append-only: cannot redefine base", '["base"]')
must_fail([[{ users = { alice = { environment = {
    repos = { extra = { type = "apk", mirror = "https://seed" } }
} } } }]], [[{ repos = { extra = { type = "apk", mirror = "https://user" } } }]],
    "USER ERROR: repos are append-only: cannot redefine extra")

must_fail("{}", "{ typo = true }", "SCHEMA ERROR: $.typo: unknown key (typo?)")
must_fail("{}", [[{ files = { bad = { path = "../outside", content = "x" } } }]],
    "SCHEMA ERROR: $.files.bad.path: must stay inside $HOME")
must_fail("{}", [[{ files = { bad = { path = "/absolute", content = "x" } } }]],
    "SCHEMA ERROR: $.files.bad.path: must stay inside $HOME")
must_fail("{}", [[{ files = { bad = { path = "a/../outside", content = "x" } } }]],
    "SCHEMA ERROR: $.files.bad.path: must stay inside $HOME")
must_fail("{}", [[{ files = { bad = { path = "", content = "x" } } }]],
    "SCHEMA ERROR: $.files.bad.path: must not be empty")
for _, bad in ipairs({ ".local/usr", ".local/usr/bin/tool", ".kodos", ".kodos/generation/9" }) do
    must_fail("{}", '{ files = { bad = { path = "' .. bad .. '", content = "x" } } }',
        "SCHEMA ERROR: $.files.bad.path: reserved for kodos user apply (would clobber the profile itself)")
end

must_fail("{}", [[{ repos = { remote = { type = "apk", mirror = "https://nope", branches = { "main" } } } }]],
    "USER ERROR: $.repos.remote: remote user repos cannot be fetched yet: give the repo a src directory")

-- #48: aur/flatpak tags are valid at user level now; userconf only carries
-- them (AUR names get built into the user store at apply, flatpak ids go
-- to the user's own flatpak instance).
out = run("{}", [[{ packages = { { repo = "aur", name = "quick" },
                                   { repo = "flatpak", name = "org.test.App" } } }]])
assert(out:find('"quick"', 1, true), "user aur package dropped")
assert(out:find('org.test.App', 1, true), "user flatpak package dropped")

-- Real system seed shape (odin's /etc/kodos/config.lua): the environment is
-- a superset — config/services/dotfiles belong to the system home layer —
-- and its packages may carry aur entries. Neither may break userconf; aur
-- seed entries flow into the merged list (#48).
out = run([[{
  users = { alice = { environment = {
    packages = { { repo = "base", name = "sl" }, { repo = "aur", name = "quickemu" } },
    config = { git = { user = { name = "A" } } },
    services = { syncthing = { enabled = true } },
    dotfiles = "some/dotfiles/repo"
  } } }
}]])
assert(out:find('"name": "sl"', 1, true), "seed base packages lost from system-shape environment")
assert(out:find('quickemu', 1, true), "aur seed package not carried into the merge")
-- config is CONSUMED now: registered settings writers turn it into argv
-- actions; only services/dotfiles stay inert system-home-layer keys. The
-- git argv carries the word "config", so the leak check can no longer be a
-- substring for it: assert what settings DOES carry, and services/dotfiles
-- do not.
assert(out:find('"settings"', 1, true), "seed config.git produced no settings")
assert(out:find('"user.name"', 1, true) and out:find('"A"', 1, true),
    "seed config.git not flattened into settings")
assert(not out:find('"services"', 1, true) and not out:find('"dotfiles"', 1, true),
    "system home-layer seed keys leaked into user profile")

out = run([[{
  users = { alice = { environment = {
    packages = { { repo = "aur", name = "only-aur" } },
    services = { x = {} }
  } } }
}]], [[{ packages = { { repo = "base", name = "user-pkg" } } }]])
assert(out:find('"name": "user-pkg"', 1, true), "system-shape seed broke user-declared packages")
assert(out:find('only-aur', 1, true), "aur-only seed entry not carried into the merge")

must_fail("{}", nil,
    "USER ERROR: no user config () and no users.alice.environment seed")

-- settings handoff (#settings): environment.config namespaces dispatch to
-- registered writers; the triple gains a settings array of argv actions.
out = run([[{ users = { alice = { environment = {
  config = {
    dconf = { ["org.gnome.desktop.interface"] = { gtk_theme = "Colloid-Dark" } },
  }
} } } }]], [[{
  config = { git = { user = { name = "User Override" } } }
}]])
assert(out:find('"writer": "dconf"', 1, true) and out:find('"writer": "git"', 1, true),
    "seed dconf + user git namespaces produced no actions")
assert(out:find('"gtk-theme"', 1, true),
    "dconf key not hyphenated for gsettings")
assert(out:find('gtk_theme', 1, true) == nil,
    "raw underscore key leaked into settings argv")
assert(out:find("'Colloid-Dark'", 1, true), "dconf string value not GVariant-quoted")

-- no config anywhere: no settings key in the triple
out = run([[{ users = { alice = { environment = {
  packages = { { repo = "base", name = "git" } }
} } } }]])
assert(not out:find('"settings"', 1, true), "settings key emitted with no config")

-- unknown config namespace: typo must be loud, not silently dropped
must_fail([[{ users = { alice = { environment = {
  config = { nope = { x = 1 } }
} } } }]], nil,
    "USER ERROR: no settings writer: nope (registered: bash, dconf, git, ssh, zsh)")

-- fetch + link (#fetch): fetched repos are declared as pure data; the triple
-- gains a fetch map the Go side resolves, and link is a third file kind that
-- passes through untouched (Go stages it as a symlink into the fetch tree)
out = run([[{ users = { alice = { environment = {
  fetch = { dotconfig = { type = "git", url = "https://example.org/dotconfig.git",
    ref = "main" } },
  files = { zshrc = { path = ".zshrc", link = "fetch:dotconfig/zsh/.zshrc" } }
} } } }]], nil)
assert(out:find('"fetch"', 1, true) and out:find('dotconfig.git', 1, true),
    "seed fetch entry not emitted in the triple")
assert(out:find('"link": "fetch:dotconfig/zsh/.zshrc"', 1, true), "link entry not passed through")
assert(out:find('"content"', 1, true) == nil, "link entry gained a content payload")

-- user configs declare fetch too (merged per name like files), and fetch:
-- src entries are NOT inlined here (the fetch tree does not exist until Go
-- resolves it) — src passes through for the Go staging to read
out = run("{}", [[{
  fetch = { dotconfig = { type = "git", url = "https://example.org/d.git" } },
  files = { cp = { path = ".cp", src = "fetch:dotconfig/zsh/.zshrc" } }
}]])
assert(out:find('"src": "fetch:dotconfig/zsh/.zshrc"', 1, true),
    "fetch: src was inlined (Go must resolve it at staging)")

must_fail("{}", [[{ files = { l = { path = ".l", link = "fetch:nope/x" } } }]],
    "SCHEMA ERROR: $.files.l.link: references undeclared fetch: nope")
must_fail("{}", [[{ files = { l = { path = ".l", src = "fetch:nope/x" } } }]],
    "SCHEMA ERROR: $.files.l.src: references undeclared fetch: nope")
must_fail("{}", [[{ files = { l = { path = ".l", link = "relative/target" } } }]],
    "SCHEMA ERROR: $.files.l.link: must be a fetch: reference (fetch:<name>/<path>)")
must_fail("{}", [[{ fetch = { r = { type = "git", url = "https://example.org/x" } },
  files = { l = { path = ".l", content = "c", link = "fetch:r/x" } } }]],
    "SCHEMA ERROR: $.files.l: must set exactly one of content, src or link")
must_fail("{}", [[{ fetch = { x = { type = "svn", url = "https://example.org/x" } } }]],
    "SCHEMA ERROR: $.fetch.x.type: must be one of: git")
must_fail("{}", [[{ fetch = { x = { type = "git" } } }]],
    "SCHEMA ERROR: $.fetch.x.url: missing required field")
must_fail("{}", [[{ fetch = { ["ba/d"] = { type = "git", url = "https://example.org/x" } } }]],
    "SCHEMA ERROR: $.fetch.ba/d: name must be a simple directory name")

-- The DOCUMENTED local user config (root README.md points here) must really
-- merge and validate: docs and example stay alive together or this fails.
local ok, out_ex = pcall(kodos_run, "userconf.lua",
    fixture([[{ users = { abuss = { environment = {
        packages = { { repo = "base", name = "git" } } } } } }]]),
    "../../example/user/config.lua", "abuss", '["base"]')
assert(ok, "example/user/config.lua must merge cleanly: "
    .. (tostring(out_ex):match("exit:%d+%s*\n([^\n]+)") or tostring(out_ex)))
assert(out_ex:find('"name": "bat"', 1, true), "example user packages not merged")
assert(out_ex:find('"name": "git"', 1, true), "system seed lost")
assert(out_ex:find('"path": ".gitconfig"', 1, true), "example user files not merged")
assert(out_ex:find('"name": "localrepo"', 1, true), "example user repo not merged")

-- #105: artifacts section reaches the profile JSON, ~/ absolutized
out = run("{}", [[{ artifacts = {
  { name = "mytool", src = "~/build/mytool", sha256 = string.rep("ab", 32) },
  { name = "corp", src = "https://ci.example.com/agent", sha256 = string.rep("cd", 32),
    version = "1.4.2" },
} }]])
assert(out:find('"artifacts"', 1, true), "artifacts section not emitted")
assert(out:find('"name": "mytool"', 1, true), "artifact entry missing from JSON")
assert(not out:find('"src": "~/', 1, true), "artifact ~/ src not absolutized")
assert(out:find('"src": "https://ci.example.com/agent"', 1, true), "URL src not passed through")
assert(out:find('"version": "1.4.2"', 1, true), "declared version not emitted")

must_fail("{}", [[{ artifacts = { { name = "a", src = "./rel/path", sha256 = string.rep("ab", 32) } } }]],
    "SCHEMA ERROR: $.artifacts[1].src: must be an https:// URL, an absolute path, or ~/... (got ./rel/path)")
must_fail("{}", [[{ artifacts = { { name = "a", src = "/x/a" } } }]],
    "SCHEMA ERROR: $.artifacts[1].sha256: missing required field")
must_fail("{}", [[{ packages = { { repo = "base", name = "mytool" } },
  artifacts = { { name = "mytool", src = "/x/mytool", sha256 = string.rep("ab", 32) } } }]],
    "SCHEMA ERROR: $.artifacts[1].name: artifact 'mytool' collides with a package name (both would be pins in one map)")

-- #104: release stanza reaches the profile JSON (no src, no crash)
out = run("{}", [[{ artifacts = {
  { name = "platypus", sha256 = string.rep("ab", 32),
    release = { owner = "abuss", repo = "platypus", tag = "v0.2.1",
                asset = "platypus_Linux_x86_64.tar.gz" } },
} }]])
assert(out:find('"release"', 1, true) and out:find('"owner": "abuss"', 1, true),
       "release stanza not emitted into profile JSON")
assert(out:find('"tag": "v0.2.1"', 1, true), "release tag not emitted")
must_fail("{}", [[{ artifacts = { { name = "a", src = "/x/a", sha256 = string.rep("ab", 32),
  release = { owner = "o", repo = "r", tag = "v", asset = "a.tar.gz" } } } }]],
    "SCHEMA ERROR: $.artifacts[1]: exactly one of src or release is required")

-- repo names reserved for the artifact provenance badges (#104 M7)
must_fail("{}", [[{ repos = { artifact = { type = "apk", mirror = "https://user" } } }]],
    "USER ERROR: $.repos.artifact: repo name is reserved for artifact provenance badges")
must_fail("{}", [[{ repos = { github = { type = "apk", mirror = "https://user" } } }]],
    "USER ERROR: $.repos.github: repo name is reserved for artifact provenance badges")

os.execute("rm -rf " .. dir)
print("PASS: userconf merge, schema, and errors")
