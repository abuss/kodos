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

    dotfiles = { -- old configs.stow(...)
        source_dir = "~/.dotfiles",
        deploy_tool = "stow",
        repo_url = "http://git.homecloud.lan/abuss/dotconfig.git",
    },
}
