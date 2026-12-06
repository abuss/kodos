-- Partitions for eszkoz — shared by both variants.
-- The old config named the disk (disk.disk_definition("/dev/nvme0n1", "34GB")).
-- BTRFS: one data partition, @ mounted at "/", @home mounted at /home
-- (subvolumes are created by the format op; default_subvol = @).
-- btrfs-progs is NOT a backend baseline: it is added in the entry files.
-- ponytail: placeholder sizes, confirm with lsblk before any real install.
local devices = {
    disk0 = {
        device = "/dev/nvme0n1",
        type = "gpt",
        efi = true,
        partitions = {
            { name = "boot", size = "512MB", type = "esp",
              filesystem = "vfat", mountpoint = "/boot", check = false },
            { name = "swap", size = "34GB", type = "linux-swap",
              filesystem = "swap" }, -- for hibernation
            { name = "root", size = "100%", type = "linux",
              filesystem = "btrfs", mountpoint = "/",
              subvol = "@", options = "compress=zstd",
              subvolumes = {
                  { name = "@home", mountpoint = "/home",
                    options = "compress=zstd" },
              } },
        },
    },
}

return devices
