-- build/usb/deb-config/debian-machine.lua — bare-metal Debian testing config.
local function sibling(rel)
    local self = debug.getinfo(1, "S").source
    self = self:sub(1, 1) == "@" and self:sub(2) or self
    local dir = self:match("^(.*)/[^/]*$") or "."
    local h = io.open(dir .. "/" .. rel)
    if not h then error("debian-machine: cannot read " .. dir .. "/" .. rel) end
    local s = h:read("*a")
    h:close()
    return s
end

return {
    repos = {
        base = {
            type = "deb",
            mirror = "https://deb.debian.org/debian",
            suite = "testing",
            components = { "main", "contrib", "non-free", "non-free-firmware" }
        }
    },

    boot = {
        bootloader = { type = "grub", efi = true, timeout = 5 },
        kernel = {
            variant = "default",
            arguments = { "console=ttyS0,115200", "console=tty0" },
            modules = { "ahci", "ata_piix", "e1000", "e1000e", "igb", "ixgbe", "nvme", "sd_mod", "uas", "usb_storage", "virtio_blk", "virtio_net", "virtio_pci" }
        },
    },

    storage = {
        devices = {
            disk0 = {
                device = "/dev/sda",
                type = "gpt",
                efi = true,
                partitions = {
                    { name = "boot", size = "512MB", type = "esp", filesystem = "vfat", mountpoint = "/boot", check = false },
                    { name = "root", size = "32GB", type = "linux", filesystem = "ext4", mountpoint = "/", options = "noatime" },
                    { name = "home", size = "100%", type = "linux", filesystem = "ext4", mountpoint = "/home", options = "noatime" },
                    { name = "swap", size = "8GB", type = "linux-swap", filesystem = "swap" },
                },
            }
        }
    },

    generations = { storage = "store", root = "/kod", keep = 5 },

    system = {
        host_name = "kodos-debian",
        timezone = "UTC",
        keyboard_layout = { layout = "us" },
        console_keymap = "us",
        locale = { default = "en_US.UTF-8" },
    },

    services = {
        ssh = { enable = true, permit_root_login = true },
        networkmanager = { enable = true },
    },

    users = {
        root = {
            name = "Root account",
            group = "root",
            home_directory = "/root",
            shell = "/bin/bash",
            create_home = false,
        },
        abuss = {
            name = "Install user",
            group = "wheel",
            supplementary_groups = {},
            home_directory = "/home/abuss",
            shell = "/bin/bash",
            create_home = true,
        },
    },

    -- NetworkManager and OpenSSH are supplied by their service declarations.
    packages = { { repo = "base", name = "sudo" } },

    files = {
        config = {
            path = "/etc/kodos/config.lua",
            content = sibling("debian-machine.lua")
        },
        debian_machine = {
            path = "/etc/kodos/debian-machine.lua",
            content = sibling("debian-machine.lua")
        },
    },
}
