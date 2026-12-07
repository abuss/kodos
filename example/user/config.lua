-- example/user/config.lua — the LOCAL user config for `kodos user apply`.
-- Install it at ~/.config/kodos/config.lua (the default path; -config FILE
-- overrides). kodos resolves users.<you>.environment from the SYSTEM config
-- (the "seed") and merges this file on top:
--   * packages merge additively (seed first, yours appended; on a name
--     collision YOUR entry wins, e.g. to change a pin),
--   * files merge per key,
--   * fetch entries merge per name (repos downloaded under ~/.kodos/fetch
--     before file staging; files reference them with fetch: references),
--   * repos are append-only: system repo names cannot be redefined, and a
--     remote user repo (mirror/branches) is refused until it gets a src dir.
-- Only packages, files, fetch and repos are accepted here — anything else
-- is a loud schema error. The base()/aur()/flatpak() prelude helpers work
-- here.
-- Note: kodos user apply refuses root; it stamps generations into ~/.kodos
-- with a private store at ~/.cache/kodos/store.
return {
    packages = extend(
        base("bat", "dust", "rage")
        -- append more arrays to extend() as needed: aur("browsh") is
        -- Arch-only and builds into the user store; flatpak("app.id") needs
        -- repos.flatpak declared in the SYSTEM config and installs into the
        -- user's own flatpak instance.
    ),
    files = {
        gitconfig = {
            path = ".gitconfig", mode = "0644",
            content = "[user]\n\tname = abuss\n\temail = abuss@example.com\n",
        },
        profile = {
            path = ".profile",
            content = '. "$HOME/.kodos/environment"\n',
        },
        -- three file kinds: content (inline), src (a file read at apply
        -- time; a fetch: src reads from a fetched repo) and link (a
        -- symlink into a fetched repo — what stow used to deploy).
        shellrc = { path = ".shellrc", src = "fetch:dotfiles/zsh/.zshrc" },
        nvim = { path = ".config/nvim", link = "fetch:dotfiles/neovim/.config/nvim" },
    },
    fetch = {
        -- downloaded (git clone / pull) into ~/.kodos/fetch/<name> before
        -- file staging; ref is a branch name.
        dotfiles = { type = "git",
            url = "https://github.com/abuss/dotconfig.git", ref = "main" },
    },
    repos = {
        -- append-only: system repo names cannot be redefined. Local dir-
        -- backed repo (the vm/repo dummy-index pattern); remote user repos
        -- (mirror over https) are refused until fetching exists.
        localrepo = { type = "apk",
            mirror = "file:///home/abuss/kodos/vm/repo",
            src = "/home/abuss/kodos/vm/repo" },
    },
}
