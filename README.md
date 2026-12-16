# kodos

Generation-based declarative machine management. One static Go binary
(embedding only the Lua toolchain — never the machine config) converges a
machine onto a declarative config: it generates an action stream, locks
every package to an exact version against the live repo indexes, stamps an
immutable generation under `/kod`, activates it via the bootloader, and
rolls back by flipping a symlink.

Supported distros today: **Alpine** (apk) and **Arch** (pacman + AUR);
flatpak as an app layer. Debian is open (issue #12).

## Build

    cd executor && go build -o kodos .

Tests: `cd executor/lua && ../kodos-exec suitetest` (the Lua suites),
`cd executor && go test ./...`, `sh build/usb/test-alpine-media.sh`,
`sh build/usb/test-arch-media.sh`, `sh hosts/new/eszkoz/test-hosts.sh`,
and `sh tools/drift.sh` (config package names vs. live repo indexes).

## Commands

    kodos apply [DIR|FILE.lua] [layer.lua ...] [--root DIR] [--dry-run]
        converge this machine onto its config
        (default /etc/kodos/config.lua; secrets.json sits beside it)
    kodos install [--config DIR|FILE.lua] [--device /dev/sdX]
                  [--binary PATH] [--yes] [--force-wipe] [--dry-run]
        install the machine onto a fresh disk from its config
    kodos status | rollback [N]
        list generations / boot default; activate an earlier generation
    kodos lock record | update | unlock
        the lockfile lifecycle: stamp the resolved closure, re-resolve
        deliberately, or release — a locked apply then reproduces it
        exactly (arch only for now)
    kodos user apply [-config FILE.lua] [-system FILE.lua]
    kodos user status | rollback [N] | shell
        per-user environment: generations under ~/.kodos, private store at
        ~/.cache/kodos/store (refuses to run as root)
    kodos shell -p PKG[@VER] ... [-- cmd]
        ephemeral per-package shell (nix-shell equivalent)
    kodos selfupdate          rebuild from git and apply (Arch)
    kodos version

## The system config

Full guide: `docs/CONFIGURATION.md` (table reference, layering, secrets,
validation). The config is a plain Lua table; configs never live in the
binary. A full working machine profile is a small tree:

    system.lua          the entry: repos, boot, storage, users, packages
    modules/            users, services, filesystems, ...
    packages/           package lists split by category
    home.lua            the per-user environment (seed for kodos user apply)

Examples: `example/eszkoz/` (Alpine profile, modular *and* monolithic
`configuration.lua` forms — the equivalence suite keeps them identical)
and `example/odin/`. Real host configs live in `hosts/new/eszkoz/`:
`alpine.lua` and `arch.lua` are standalone entries sharing the modules:

    kodos install --config hosts/new/eszkoz/arch.lua --dry-run \
        --device /dev/nbd99 --root /tmp/opencode/kodos-target

Storage supports GPT partitions, ext4/btrfs/vfat/swap, and btrfs
subvolumes (`subvol = "@"`, `subvolumes`, `default_subvol`; the eszkoz
hosts run `@` at `/` and `@home` at `/home`, compress=zstd).

## Your local user config (`kodos user apply`)

Each user gets their own profile: packages, home files, and a PATH that
leads with the user store. The result is resolved from **two** sources —
the system seed (`users.<you>.environment` in the machine config, e.g.
`example/eszkoz/home.lua`) merged with your own local config:

    ~/.config/kodos/config.lua          (default; -config FILE to override)

Only six keys are accepted there — `packages`, `files`, `fetch`, `repos`, `config`, `artifacts`:

    return {
        packages = extend(
            base("bat", "dust", "rage")
            -- append more arrays: aur(...) is Arch-only,
            -- flatpak(...) needs repos.flatpak in the system config
        ),
        files = {
            gitconfig = { path = ".gitconfig", mode = "0644",
                content = "[user]\n\tname = abuss\n" },
            -- link: a symlink into a fetched repo (the stow deploy, as data)
            nvim = { path = ".config/nvim", link = "fetch:dotfiles/neovim/.config/nvim" },
        },
        fetch = {
            -- git repos downloaded into ~/.kodos/fetch/<name> before
            -- file staging; ref is a branch name
            dotfiles = { type = "git",
                url = "https://github.com/abuss/dotconfig.git", ref = "main" },
        },
        repos = {
            -- append-only: system repo names cannot be redefined;
            -- local dir-backed repos only (remote user repos: not yet)
            localrepo = { type = "apk",
                mirror = "file:///home/abuss/kodos/vm/repo",
                src = "/home/abuss/kodos/vm/repo" },
        },
        config = {
            -- config.<namespace> dispatches to a registered settings
            -- writer: dconf keys are gsettings schema ids, git nests to
            -- dotted --global keys
            git = { user = { name = "abuss", email = "abuss@example.com" } },
            dconf = { ["org.gnome.desktop.interface"] = {
                gtk_theme = "Colloid-Dark" } },
        },
    }

A full runnable copy is `example/user/config.lua` (the userconf suite
merges and validates it, so this cannot rot silently). Semantics:

- packages merge **additively**: seed first, yours appended; on a name
  collision your entry wins (that's how you re-pin a seeded package),
- `files` is a `$HOME`-relative farm (path escapes and `.kodos/`
  collisions are rejected), merged per key over the seed's files; each
  entry carries exactly one of `content` (inline), `src` (a file read at
  apply time) or `link` (a symlink into a fetched repo),
- `fetch` entries (merged per name) are git repos cloned/pulled into
  `~/.kodos/fetch/<name>` before file staging; `link` entries and
  `fetch:`-prefixed `src`s reference them as `fetch:<name>/<path>`. A
  link stages inside the generation so the farm link chains through it:
  conflict refusal, aged-out unlinks and the atomic flip all apply to
  trees, and an offline re-apply keeps the last fetched content. stow is
  not in the core — anyone wanting it registers their own settings
  handler (`executor/lua/settings.lua` header has the recipe),
- user repos are append-only and locked after the system repos,
- `config` namespaces dispatch to registered settings writers (`dconf`
  → `gsettings set`, `git` → `git config --global`, `zsh`/`bash` →
  owned `.zshrc`/`.bashrc` line lists, `ssh` → `~/.ssh/config` host
  blocks); the actions run as
  you AFTER the generation activates, and a missing tool or schema is a
  printed `SKIP`, not a failure — the same config works headless. New
  writers are registered in `executor/lua/settings.lua`; the recipe is
  that file's header,
- `kodos user apply` locks against the system repo indexes, fetches into
  `~/.cache/kodos/store`, stamps `~/.kodos/generation/N`, re-farms the
  home files, and writes `~/.kodos/environment` (source it from your
  shell profile);
- `kodos user shell` runs your `$SHELL` with the user generation's
  packages first on PATH; `kodos user status`/`rollback [N]` inspect and
  move the generations.

Note: `users.*.environment` packages are NOT installed by the system
`kodos apply` — the user level owns them. The exception is the login
shell itself (`users.*.shell` resolves from system /usr before any user
farm exists), so name its package (`zsh`, `bash`, ...) in system packages.

## Historical documents

The Nov-2026 feasibility studies and reviews are archived under
`docs/history/` (dated banners; do not follow their commands). The
install runbook is `docs/INSTALL.md`; the Alpine/Arch installer media
notes are `build/usb/README.md` and `build/usb/README-arch.md`; live
backlog is `NEXT.md`.
