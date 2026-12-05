package main

// flatpak.go — flatpak apps (#12 v1). Apps are STATE: they live in
// /var/lib/flatpak (system) and ~/.local/share/flatpak (user), never in a
// generation tree. That is why these ops run AFTER activate_generation
// (the flatpak binary comes from the new /usr) and why the lockfile keeps
// app ids floating: Flathub is the version authority and has no old refs
// to pin. v1 is install-only — flatpak never uninstalls on config removal,
// same honest tradeoff as AUR v1.

import (
	"fmt"
	"strings"
)

// flatpakBootstrapDefer: apps/remotes are converging STATE — the post-boot
// `kodos apply` on the live system re-runs them for free — so during a
// bootstrap install (chroot != "/") any flatpak op failure is a WARNING and
// a defer, never a stream killer. The resolv.conf-absence guard (#58) was
// wrong: ensureChrootMounts seeds one into the chroot (ops.go), so it never
// fired while chroot-side DNS was still dead ("Could not resolve hostname"
// killed the odin stream pre-bootloader, field round 2026-12-05). On the
// live root (chroot "/") failures stay fatal: there is no later apply.
func (e *executor) flatpakBootstrapDefer(op string, out string) bool {
	if e.s.chroot == "/" {
		return false
	}
	fmt.Printf("WARNING: %s: %s — deferred to first post-boot apply (bootstrap)\n",
		op, strings.TrimSpace(out))
	return true
}

func (e *executor) configureFlatpakRemote(act map[string]any) error {
	name, url := field(act, "name"), field(act, "url")
	if name == "" || url == "" {
		return fmt.Errorf("configure_flatpak_remote: name/url required")
	}
	if out, err := e.chrootShOut(fmt.Sprintf("flatpak remote-add --if-not-exists %s %s", name, url)); err != nil {
		if e.flatpakBootstrapDefer(fmt.Sprintf("configure_flatpak_remote %s", name), out) {
			return nil
		}
		return fmt.Errorf("configure_flatpak_remote %s: %s", name, strings.TrimSpace(out))
	}
	// remotes are per-instance: user-scope installs need it in the user's
	// own instance too.
	for _, u := range strList(act, "users") {
		if out, err := e.chrootShOut(fmt.Sprintf("su - %s -c \"flatpak remote-add --user --if-not-exists %s %s\"", u, name, url)); err != nil {
			if e.flatpakBootstrapDefer(fmt.Sprintf("configure_flatpak_remote %s (user %s)", name, u), out) {
				continue
			}
			return fmt.Errorf("configure_flatpak_remote %s (user %s): %s", name, u, strings.TrimSpace(out))
		}
	}
	return nil
}

func (e *executor) installFlatpak(act map[string]any) error {
	ids := strList(act, "ids")
	if len(ids) == 0 {
		return nil
	}
	remote := field(act, "remote")
	if remote == "" {
		remote = "flathub"
	}
	user := field(act, "user")
	args := remote + " " + strings.Join(ids, " ")
	var script string
	if user == "" {
		script = fmt.Sprintf("flatpak install -y --noninteractive %s", args)
	} else {
		script = fmt.Sprintf("su - %s -c \"flatpak install -y --noninteractive --user %s\"", user, args)
	}
	fmt.Printf("  flatpak install %s: %s\n", remote, strings.Join(ids, " "))
	if out, err := e.chrootShOut(script); err != nil {
		if e.flatpakBootstrapDefer(fmt.Sprintf("install_flatpak %s", remote), out) {
			return nil
		}
		return fmt.Errorf("install_flatpak %s: %s", remote, strings.TrimSpace(out))
	}
	return nil
}

// userInstallFlatpak installs user-scoped apps (#48): flatpak's native
// --user instance (~/.local/share/flatpak), remote mirroring the system
// config's repos.flatpak. Apps are STATE — no store entry, no pin, no
// farm involvement — and install-only, exactly like the system path.
// Runs after farm activation with the farm's bin on PATH: a user profile
// may carry the flatpak binary itself.
func userInstallFlatpak(remote, url string, ids []string) error {
	if out, err := shRun(fmt.Sprintf("flatpak remote-add --user --if-not-exists %s %s", remote, url)); err != nil {
		return fmt.Errorf("user flatpak remote %s: %s", remote, strings.TrimSpace(out))
	}
	fmt.Printf("  flatpak install --user %s: %s\n", remote, strings.Join(ids, " "))
	script := fmt.Sprintf("flatpak install -y --noninteractive --user %s %s", remote, strings.Join(ids, " "))
	if out, err := shRun(script); err != nil {
		return fmt.Errorf("user flatpak install: %s", strings.TrimSpace(out))
	}
	return nil
}
