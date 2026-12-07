# eszkoz — ported from hosts/old/eszkoz

Two standalone configs of the same host, current dialect:

- `alpine.lua` — apk v3.24, grub, headless (no DE), no AUR, en_US.UTF-8
- `arch.lua` — Arch (rackspace mirror), systemd-boot, GNOME + COSMIC
  (cosmic-greeter), yay/AUR, en_CA.UTF-8

Shared parts: `modules/` (users, services, filesystems),
`packages/all-packages.lua` (distro-neutral canonical names), `home.lua`
(abuss user environment; `aur()` entries act only on the Arch backend;
dotfiles = `fetch` of github.com/abuss/dotconfig + one `files.link`
entry per stow package — no stow in the core).

```
kodos install --config hosts/new/eszkoz/alpine.lua --dry-run --device /dev/nvme0n1
kodos install --config hosts/new/eszkoz/arch.lua   --dry-run --device /dev/nvme0n1
```

Verify: `sh test-hosts.sh` (schema + real distro indexes + IR pins +
full `kodos install --dry-run` on both).

Dropped from the old declaration (no current equivalent, noted at each
site): WhiteSur theme builders (theme content is dotfiles; selection
lives in home.lua config.dconf, along with the old gnome.lua dconf
dict), memtest boot entry, cifs/nfs automounts, ipv6=false,
LC_* locale trims, system-level AUR (AUR apps moved to user-level),
desktop exclude_packages.
