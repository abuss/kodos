-- Package categories for eszkoz — DISTRO-NEUTRAL canonical names.
-- Ported from hosts/old/eszkoz: top-level list + cli.lua + development.lua +
-- extra.lua merged, categories preserved. The backend maps canonical -> distro
-- names; names absent on one distro live in the entry files' *_only lists
-- (alpine.lua / arch.lua), not here. Flatpak ids are Flathub names (both).
-- Dropped as unsupportable: power-profiles-daemon stays (both indexes have it);
-- the old fonts{} list maps onto the canonical font-* names below.
local k = require("kodos")
local base, flatpak, extend = k.base, k.flatpak, k.extend

local all = {
    system = base("iw", "stow", "mc", "less", "neovim", "htop", "libgtop",
                  "power-profiles-daemon", "system-config-printer", "git",
                  "distrobox", "podman", "podman-compose", "podman-docker",
                  "qemu", "libvirt", "dnsmasq", "spice-gtk", "remmina",
                  "papers", "firefox", "openssh",
                  -- sudo: users sit in wheel; without it there is no
                  -- privilege path on the installed machine (odin 2026-12-07)
                  "sudo",
                  "sane", "sane-airscan",
                  -- zsh: users.abuss.shell = /usr/bin/zsh must resolve from
                  -- system /usr at login, before any ~/.kodos farm exists
                  -- -> system closure, not just the user environment.
                  "zsh"), -- old hardware.sane
    cli_tools = base("ripgrep", "fd", "fzf", "broot", "lsd", "btop", "zoxide",
                     "lazygit", "wget", "tmux", "yazi", "zellij", "dua-cli",
                     "dust", "hyperfine", "gping", "fastfetch", "github-cli",
                     "wezterm"),
    dev_tools = base("gcc", "g++", "cmake", "make", "ninja", "clang", "lldb",
                     "rustup", "lua", "lua-language-server", "node", "go",
                     "python3", "uv", "ruff", "zig", "nim", "gitg", "meld",
                     "mise", "emacs", "micro"),
    ai_ml = base("ollama"), -- vulkan stack is Arch-only (see arch.lua)
    fonts = base("font-noto", "font-noto-emoji", "font-dejavu",
                 "font-liberation", "font-fira-code"),
    flatpak_apps = flatpak("io.freetubeapp.FreeTube", "org.gnome.Firmware",
                           "md.obsidian.Obsidian", "dev.zed.Zed",
                           "com.mattjakeman.ExtensionManager"),
}

all.all = extend(all.system, all.cli_tools, all.dev_tools, all.ai_ml,
                 all.fonts, all.flatpak_apps)

return all
