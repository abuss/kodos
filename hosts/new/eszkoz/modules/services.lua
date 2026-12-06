-- System services for eszkoz — DISTRO-NEUTRAL, shared by both variants.
-- Ported from hosts/old/eszkoz/configuration.lua services{} + hardware{}.
-- Keyed by neutral service name; the backend maps each to packages/unit/settings.
--   old openssh            -> ssh            old cups    -> printing
--   old hardware.pipewire  -> audio          old hardware.sane -> sane pkgs
-- The old systemd.mount block (cifs //mmserver.lan/NAS1, nfs homenas2.lan) and
-- network.ipv6=false have no current equivalent: dropped.
local base = require("kodos").base

local services = {
    networkmanager = { enable = true },
    udev = { enable = true },
    syslog = { enable = true },
    ssh = {
        enable = true,
        permit_root_login = false,  -- old settings.PermitRootLogin = false
        password_authentication = true,
        port = 22,
    },
    printing = {
        enable = true,
        -- old extra_packages: gutenprint kept; aur:brother-dcp-l2550dw dropped
        -- (system-level AUR is not supported; the driver stays a manual install).
        packages = base("gutenprint"),
    },
    bluetooth = { enable = true },
    avahi = { enable = true },
    tailscale = {
        enable = true,
        packages = base("tailscale", "tailscale-openrc"),
    },
    audio = {
        enable = true,
        -- old pipewire extra_packages: pipewire-alsa, pipewire-pulse
        -- (pipewire + pulse compat are already the backend baseline).
        packages = base("pipewire-alsa", "pipewire-jack"),
    },
    input = { enable = true },
    -- no backend entry for fwupd: escape hatch with config-provided packages
    -- (verified on both indexes).
    fwupd = { enable = true, packages = base("fwupd") },
}

return services
