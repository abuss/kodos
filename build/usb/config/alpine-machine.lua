-- build/usb/config/alpine-machine.lua — bare-metal Alpine install config.
-- Standalone (no embedded base): a minimal bootable Alpine, the Alpine twin of
-- arch-machine.lua. The apk backend provides alpine-base/openrc/dbus/mkinitfs/
-- tzdata plus the kernel and grub, so this file only names repos, layout,
-- identity, services and the one extra package.
--
-- Copy this payload to /root/kodos on the booted Alpine live stick, edit
-- storage.devices.disk0.device for the real disk (lsblk), then run
-- run-install.sh.
local function sibling(rel)
    local self = debug.getinfo(1, "S").source
    self = self:sub(1, 1) == "@" and self:sub(2) or self
    local dir = self:match("^(.*)/[^/]*$") or "."
    local h = io.open(dir .. "/" .. rel)
    if not h then error("alpine-machine: cannot read " .. dir .. "/" .. rel) end
    local s = h:read("*a")
    h:close()
    return s
end

return {
    repos = {
        base = {
            type = "apk",
            mirror = "https://dl-cdn.alpinelinux.org/alpine/v3.24",
            branches = { "main", "community" }
        }
    },

    boot = {
        bootloader = { type = "grub", efi = true, timeout = 5 },
        -- console order is load-bearing: the LAST console= owns /dev/console,
        -- so userspace output and the login prompt land on the screen. ttyS0
        -- stays first so kernel messages still reach qemu -nographic rounds.
        kernel = { arguments = { "console=ttyS0,115200", "console=tty0" } },
    },

    -- GPT + ESP + fixed ext4 root + separate /home (rest of the disk) + swap.
    -- Same shape as the Arch layout: home carries "100%" and the planner
    -- deducts the fixed sizes that come AFTER it. The installer rewrites
    -- disk0's device when --device differs from this default.
    storage = {
        devices = {
            disk0 = {
                device = "/dev/sda",
                type = "gpt",
                efi = true,
                partitions = {
                    {
                        name = "boot",
                        size = "512MB",
                        type = "esp",
                        filesystem = "vfat",
                        mountpoint = "/boot",
                        check = false
                    },
                    {
                        name = "root",
                        size = "32GB",
                        type = "linux",
                        filesystem = "ext4",
                        mountpoint = "/",
                        options = "noatime"
                    },
                    {
                        name = "home",
                        size = "100%",
                        type = "linux",
                        filesystem = "ext4",
                        mountpoint = "/home",
                        options = "noatime"
                    },
                    {
                        name = "swap",
                        size = "8GB",
                        type = "linux-swap",
                        filesystem = "swap"
                    },
                },
            }
        }
    },

    generations = { storage = "store", root = "/kod", keep = 5 },

    system = {
        host_name = "kodos-box",
        timezone = "America/Edmonton",
        keyboard_layout = { layout = "us" },
        console_keymap = "us",
        locale = { default = "en_US.UTF-8" },
        -- Dual console: tty0 keeps bare-metal VGA output; ttyS0 makes
        -- qemu -nographic boot visible.
        serial_console = true,
    },

    services = {
        ssh = { enable = true, permit_root_login = true },
        networkmanager = { enable = true },
    },

    -- Passwords arrive from the installer's 0600 secrets sidecar; never here.
    users = {
        root = {
            name = "Root account",
            group = "root",
            home_directory = "/root",
            shell = "/bin/sh", -- Alpine default (busybox ash)
            create_home = false,
        },
        abuss = {
            name = "Install user",
            group = "wheel",
            home_directory = "/home/abuss",
            shell = "/bin/sh",
            create_home = true,
        },
    },

    -- The apk backend already pulls alpine-base, the kernel and grub; sudo is
    -- the one thing the minimal image needs that it does not ship.
    packages = { { repo = "base", name = "sudo" } },

    files = {
        -- NanoVM field round 2026-11-16: Alpine's mkinitfs 'kms' feature
        -- sweeps the whole GPU driver tree plus every module's firmware
        -- blobs into the initramfs (~180MB), which NanoVM's minimal UEFI
        -- stub refused to start. Only disk/net drivers are needed before
        -- the root mount; the GPU comes up under openrc.
        mkinitfs = {
            path = "/etc/mkinitfs/mkinitfs.conf",
            content = [[features="ata base cdrom ext4 keymap mmc nvme raid scsi usb virtio"]]
        },
        -- Alpine has no auto_machine_id (that is an Arch-backend feature), so
        -- declare the identity here or dbus has none on first boot. {MACHINE_ID}
        -- expands at write time to the target's id: a fresh random id on the
        -- first install, the existing one reused on later applies.
        machine_id = {
            path = "/etc/machine-id",
            mode = "0444",
            content = "{MACHINE_ID}\n"
        },
        -- The installed /etc/kodos/config.lua IS this file's content; its files
        -- entries call sibling(), so ship the sibling beside it too or a day-2
        -- apply on the machine cannot resolve it (same reason arch ships
        -- arch-machine.lua next to config.lua).
        config = {
            path = "/etc/kodos/config.lua",
            content = sibling("alpine-machine.lua")
        },
        alpine_machine = {
            path = "/etc/kodos/alpine-machine.lua",
            content = sibling("alpine-machine.lua")
        },
    },
}