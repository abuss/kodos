-- Home environment for 'abuss' — shared by both variants.
-- Ported from hosts/old/eszkoz users.abuss: programs{} (git/starship/fish/zsh/
-- neovim/helix/emacs+extra_packages) become plain environment packages; the
-- dconf dict (gnome.lua) lands in config.dconf (kodos user apply runs the
-- gsettings/git writers). WhiteSur theme builders dropped: theme CONTENT is
-- dotfiles territory, theme SELECTION is a dconf setting. dotfile_manager ->
-- fetch(dotconfig) + files.link entries (the stow deploy, as data).
-- aur() entries act only on the Arch backend (AUR is user-level only there);
-- Alpine ignores them silently.
local k = require("kodos")
local base, aur, extend = k.base, k.aur, k.extend

return {
    packages = extend(
        base("zsh", "fish", "starship", "neovim", "helix", "emacs",
             "aspell", "aspell-en", -- old emacs extra_packages
             "git", "micro"),
        -- old system-list AUR apps land here: system-level AUR is not
        -- supported, user-level is (the user's account runs the builder).
        -- uxplay exists natively on Alpine (see alpine.lua); quickemu not.
        aur("visual-studio-code-bin", "brave-bin", "vscodium-bin",
            "quickemu", "uxplay", "megasync-bin", "rslsync",
            "anycubicslicernext-bin")),

    config = {
        git = { -- old programs.git config
            user = { name = "Antal Buss", email = "antal.buss@gmail.com" },
            core = { editor = "helix" },
        },

        -- Old gnome.lua dconf dict, ported: keys are gsettings SCHEMA ids
        -- (the old file mixed dconf paths and ids; gsettings CLI normalizes
        -- underscore key spelling, so keys stay as authored). On the headless
        -- Alpine variant every gsettings action just SKIPs (no schema).
        -- Dropped from the port: stale weather locations (raw GVariant of
        -- Edmonton data) and the recursive-schema custom media keybindings
        -- (gsettings cannot set recursive paths; theme-content builders are
        -- dotfiles territory, see header).
        dconf = {
            ["org.gnome.desktop.background"] = {
                color_shading_type = "solid",
                picture_options = "zoom",
                picture_uri = "file:///home/abuss/.config/background",
                picture_uri_dark = "file:///home/abuss/.config/background",
                primary_color = "#000000000000",
                secondary_color = "#000000000000",
            },
            ["org.gnome.desktop.datetime"] = {
                automatic_timezone = true,
            },
            ["org.gnome.desktop.interface"] = {
                color_scheme = "prefer-dark",
                cursor_theme = "Adwaita",
                font_antialiasing = "rgba",
                font_hinting = "slight",
                gtk_theme = "Colloid-Dark",
                icon_theme = "Colloid-nordic",
                show_battery_percentage = true,
            },
            ["org.gnome.desktop.peripherals.mouse"] = {
                natural_scroll = true,
            },
            ["org.gnome.desktop.peripherals.touchpad"] = {
                two_finger_scrolling_enabled = true,
            },
            ["org.gnome.desktop.wm.keybindings"] = {
                switch_to_workspace_1 = { "<Alt>1" },
                switch_to_workspace_2 = { "<Alt>2" },
                switch_to_workspace_3 = { "<Alt>3" },
                switch_to_workspace_4 = { "<Alt>4" },
            },
            ["org.gnome.desktop.wm.preferences"] = {
                button_layout = "appmenu:minimize,maximize,close",
                focus_mode = "sloppy",
                num_workspaces = 4,
                workspace_names = { "Workspace 1", "Workspace 2",
                                    "Workspace 3", "Workspace 4" },
            },
            ["org.gnome.mutter"] = {
                dynamic_workspaces = false,
                experimental_features = { "scale-monitor-framebuffer" },
                workspaces_only_on_primary = true,
            },
            ["org.gnome.shell"] = {
                enabled_extensions = {
                    "apps-menu@gnome-shell-extensions.gcampax.github.com",
                    "appindicatorsupport@rgcjonas.gmail.com",
                    "blur-my-shell@aunetx",
                    "dash-to-dock@micxgx.gmail.com",
                    "status-icons@gnome-shell-extensions.gcampax.github.com",
                    "user-theme@gnome-shell-extensions.gcampax.github.com",
                    "workspace-indicator@gnome-shell-extensions.gcampax.github.com",
                    "monitor@astraext.github.io",
                    "weatheroclock@CleoMenezesJr.github.io",
                    "tailscale@joaophi.github.com",
                },
            },
            ["org.gnome.shell.extensions.dash-to-dock"] = {
                custom_theme_shrink = true,
                dash_max_icon_size = 32,
                disable_overview_on_startup = true,
                dock_position = "RIGHT",
                show_trash = false,
            },
            ["org.gnome.shell.extensions.user-theme"] = {
                name = "WhiteSur-Dark-alt-grey",
            },
        },
    },

    services = {
        syncthing = { -- old user service: shipped disabled
            enable = false,
            settings = {
                gui_address = "0.0.0.0:8384",
            },
        },
    },

    files = {
        -- old users.abuss.openssh_authorized.keys. A PUBLIC key: config
        -- data, not a secret. Seeded to `kodos user apply`, which stages
        -- it $HOME-relative with the given mode (sshd insists on 0600).
        authorized_keys = {
            path = ".ssh/authorized_keys",
            content = [[ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAACAQDOA6V+TZJ+BmBAU4FB0nbhYQ9XOFZwCHdwXTuQkb77sPi6fVcbzso5AofUc+3DhfN56ATNOOslvjutSPE8kIp3Uv91/c7DE0RHoidNl3oLre8bau2FT+9AUTZnNEtWH/qXp5+fzvGk417mSL3M5jdoRwude+AzhPNXmbdAzn08TMGAkjGrMQejXItcG1OhXKUjqeLmB0A0l3Ac8DGQ6EcSRtgPCiej8Boabn21K2OBfq64KwW/MMh/FWTHndyBF/lhfEos7tGPvrDN+5G05oGjf0fnMOxsmAUdTDbtOTTeMTvDwjJdzsGUluEDbWBYPNlg5wacbimkv51/Bm4YwsGOkkUTy6eCCS3d5j8PrMbB2oNZfByga01FohhWSX9bv35KAP4nq7no9M6nXj8rQVsF0gPndPK/pgX46tpJG+pE1Ul6sSLR2jnrN6oBKzhdZJ54a2wwFSd207Zvahdx3m9JEVhccmDxWltxjKHz+zChAHsqWC9Zcqozt0mDRJNalW8fRXKcSWPGVy1rfbwltiQzij+ChCQQlUG78zW8lU7Bz6FuyDsEFpZSat7jtbdDBY0a4F0yb4lkNvu+5heg+dhlKCFj9YeRDrnvcz94OKvAZW1Gsjbs83n6wphBipxUWku7y86iYyAAYQGKs4jihhYWrFtfZhSf1m6EUKXoWX87KQ== antal.buss@gmail.com
]],
            mode = "0600",
        },

        -- Dotfiles from the fetched repo: link entries deploy the fetched
        -- trees as symlinks (what stow --restow did by hand). The repo is a
        -- stow-package layout — pkg/<tree> maps under $HOME — so each entry
        -- is one stow package's target: whole config TREES for the tools,
        -- plain files for the shell. Editing a linked file edits the repo
        -- checkout directly (git status shows it), exactly like stow.
        -- background/face (dropped as "unmanaged" in the first port) are
        -- covered too: the dconf picture_uri below points at .config/background.
        zshrc = { path = ".zshrc", link = "fetch:dotconfig/zsh/.zshrc" },
        -- farm bootstrap: zsh reads .zshenv on EVERY invocation (login,
        -- interactive, scripts, ssh) — .profile is not read by zsh, so the
        -- ~/.kodos/environment PATH export needs this hook or the farm is
        -- invisible (odin 2026-12-07: starship installed, "not found").
        zshenv = { path = ".zshenv",
            content = '. "$HOME/.kodos/environment"\n' },
        p10k = { path = ".p10k.zsh", link = "fetch:dotconfig/zsh/.p10k.zsh" },
        dir_colors = { path = ".dir_colors", link = "fetch:dotconfig/home/.dir_colors" },
        face = { path = ".face", link = "fetch:dotconfig/home/.face" },
        background = { path = ".config/background",
            link = "fetch:dotconfig/home/.config/background" },
        starship = { path = ".config/starship.toml",
            link = "fetch:dotconfig/starship/.config/starship.toml" },
        emacs = { path = ".config/emacs", link = "fetch:dotconfig/emacs/.config/emacs" },
        ghostty = { path = ".config/ghostty", link = "fetch:dotconfig/ghostty/.config/ghostty" },
        helix = { path = ".config/helix", link = "fetch:dotconfig/helix/.config/helix" },
        mc = { path = ".config/mc", link = "fetch:dotconfig/mc/.config/mc" },
        nvim = { path = ".config/nvim", link = "fetch:dotconfig/neovim/.config/nvim" },
    },

    -- fetched repos, resolved by user apply into ~/.kodos/fetch BEFORE file
    -- staging; the link entries above reference them (fetch:<name>/<path>).
    -- ref = branch name. stow is gone from the core: anyone wanting it
    -- registers their own settings handler (see settings.lua header recipe).
    fetch = {
        dotconfig = { type = "git",
            url = "https://github.com/abuss/dotconfig.git", ref = "main" },
    },
}
