-- User accounts for eszkoz — shared by both port variants (alpine.lua, arch.lua).
-- Ported from hosts/old/eszkoz/configuration.lua users{}.
-- DICT keyed by username; abuss's `environment` (home.lua) is attached in the
-- entries. No password hashes: the old config carried one, secrets never
-- belong in the config file (injected by the executor).
-- The old openssh_authorized keys block has no current equivalent (the schema
-- has no authorized-keys field); keys are managed outside kodos for now.
local users = {
    root = {
        name = "Root account",
        group = "root",
        supplementary_groups = { "wheel" },
        home_directory = "/root",
        shell = "/bin/sh",
        no_password = true,
        create_home = false,
    },
    abuss = {
        name = "Antal Buss",
        group = "users",
        supplementary_groups = { "wheel", "audio", "video", "input",
            "lp", "docker", "kvm" },
        home_directory = "/home/abuss",
        shell = "/usr/bin/zsh", -- the old config's shell; zsh ships in system packages
        create_home = true,
    },
}

return users
