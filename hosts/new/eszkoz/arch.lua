-- Configuration: eszkoz (ARCH variant) — port of hosts/old/eszkoz.
-- The old config WAS this machine on Arch: same repos (rackspace mirror,
-- yay, flathub), same systemd-boot, same en_CA.UTF-8 locale, same DE pair
-- (GNOME + COSMIC). Shared parts live in modules/, packages/, home.lua.

-- Self-location preamble (see example/eszkoz/system.lua).
do
    local info = debug and debug.getinfo and debug.getinfo(1, "S")
    local dir = info and info.source and info.source:match("^@?(.*)/[^/]+$")
    if dir and dir ~= "" then
        package.path = dir .. "/?.lua;" .. dir .. "/?/init.lua;" .. package.path
    end
end

local k = require("kodos")
local base, extend = k.base, k.extend

local users = require("modules.users")
local home = require("home")
users.abuss.environment = home

local eszkoz = {
    repos = {
        base = {
            type = "arch",
            mirror = "https://mirror.rackspace.com/archlinux",
        },
        flatpak = { type = "flatpak", name = "flathub",
            url = "https://dl.flathub.org/repo/flathub.flatpakrepo" },
        aur = { type = "aur", helper = "yay" },
    },

    boot = {
        bootloader = { type = "systemd-boot", efi = true, timeout = 10 },
        kernel = {
            modules = { "xhci_pci", "ehci_pci", "ohci_pci", "virtio_pci",
                        "virtio_blk", "ahci", "usbhid", "sr_mod" },
        }, -- old loader.include = memtest86+: no current equivalent, dropped
    },

    storage = { devices = require("modules.filesystems") },

    generations = { storage = "store", root = "/kod", keep = 5 },

    system = {
        host_name = "eszkoz",
        timezone = "America/Edmonton",
        keyboard_layout = { layout = "us" },
        console_keymap = "us",
        -- old extra_settings (LC_* = en_CA) have no current equivalent: dropped
        locale = { default = "en_CA.UTF-8",
                   extra = { "en_US.UTF-8", "en_GB.UTF-8" } },
        serial_console = false,
    },

    services = require("modules.services"),

    users = users,

    -- old desktop block: GNOME + COSMIC both on, cosmic-greeter (as before).
    -- Old exclude_packages (gnome-tour, yelp) have no mechanism: dropped.
    -- Old AUR shell extensions (dash-to-dock, blur-my-shell, arc-menu,
    -- gsconnect) are system-level AUR: unsupported, dropped.
    desktop = {
        display_manager = "cosmic-greeter",
        desktops = {
            gnome = { enable = true, extra_packages = base(
                "gnome-tweaks", "showtime", "gnome-connections",
                "gnome-shell-extension-appindicator",
                "gnome-shell-extension-weather-oclock") },
            cosmic = { enable = true },
        },
    },

    packages = extend(
        require("packages.all-packages").all,
        -- Arch side of the split names (Alpine side lives in alpine.lua):
        base("ghostty", "duf", "glow", "tldr", "pyright", "python-lsp-server",
             "nvtop", "harper", "btrfs-progs", -- filesystems.lua: not baseline
             "ggml-vulkan", "vulkan-radeon", "ollama-vulkan", -- old AI stack
             "vivaldi", "vivaldi-ffmpeg-codecs",
             "ttf-nerd-fonts-symbols", "ttf-firacode-nerd",
             "ttf-sourcecodepro-nerd", "ttf-fira-sans",
             "adobe-source-serif-fonts", "ttf-ubuntu-font-family")),
}

return eszkoz
