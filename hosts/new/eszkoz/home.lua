-- Home environment for 'abuss' — shared by both variants.
-- Ported from hosts/old/eszkoz users.abuss: programs{} (git/starship/fish/zsh/
-- neovim/helix/emacs+extra_packages) become plain environment packages;
-- deploy_config flags and the dconf (gnome.lua) + WhiteSur theme builders have
-- no current equivalent: dropped. dotfile_manager -> dotfiles (same shape).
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
    },

    dotfiles = { -- old configs.stow(...)
        source_dir = "~/.dotfiles",
        deploy_tool = "stow",
        repo_url = "http://git.homecloud.lan/abuss/dotconfig.git",
    },
}
