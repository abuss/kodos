-- Configuration: eszkoz (ALPINE variant) — port of hosts/old/eszkoz.
-- Same host declaration as arch.lua; the distro is declared once in repos.
-- Old was Arch-first; on Alpine these change: grub (Alpine backend has no
-- systemd-boot), en_US.UTF-8 (musl has no en_CA), no DE (the Alpine backend
-- offers no desktop session sets), no AUR, and per-distro package extras below.

-- Self-location preamble: make modules/, packages/, home.lua importable
-- whoever loads this file (same pattern as example/eszkoz/system.lua).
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
            type = "apk",
            mirror = "https://dl-cdn.alpinelinux.org/alpine/v3.24",
            branches = { "main", "community" },
        },
        flatpak = { type = "flatpak", name = "flathub",
            url = "https://dl.flathub.org/repo/flathub.flatpakrepo" },
        -- no aur repo: AUR is Arch-only
    },

    boot = {
        -- old systemd-boot stays on the Arch entry; Alpine backend maps grub.
        bootloader = { type = "grub", efi = true, timeout = 10 },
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
        -- old default en_CA.UTF-8: musl-locales has no en_CA (see backend
        -- locale whitelist); en_US is the closest available.
        locale = { default = "en_US.UTF-8" },
        serial_console = false,
    },

    services = require("modules.services"),

    users = users,

    -- old desktop block (GNOME + COSMIC, cosmic-greeter): the Alpine backend
    -- has no session sets to carry it — the Alpine box stays headless.
    desktop = nil,

    packages = extend(
        require("packages.all-packages").all,
        -- Alpine side of the split names (Arch side lives in arch.lua):
        base("uxplay", -- old aur:uxplay — packaged natively on Alpine
             "font-nerd-fonts-symbols", "nerd-fonts",
             "btrfs-progs")), -- filesystems.lua is btrfs; not a baseline pkg
}

return eszkoz
