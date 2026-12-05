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
	"os"
	"path/filepath"
	"strings"
)

// flatpakBootstrapDeferred: bootstrap installs chroot into a scratch root
// whose /etc has no resolv.conf (nothing seeds one pre-boot), so chroot-side
// DNS is dead and flatpak's remote-add/install die on hostname resolution
// (killed the odin reinstall stream pre-bootloader, field round 2026-12-05).
// Defer with a warning instead of failing the stream: the post-boot
// `kodos apply` on a live system (working resolv.conf) converges remotes and
// apps. Same warn-and-defer shape as the AUR bootstrap defer (#57). In-place
// applies run against the live root, which has a resolv.conf, and never defer.
func (e *executor) flatpakBootstrapDeferred() bool {
	_, err := os.Stat(filepath.Join(e.s.chroot, "etc", "resolv.conf"))
	return err != nil
}

func (e *executor) configureFlatpakRemote(act map[string]any) error {
	name, url := field(act, "name"), field(act, "url")
	if name == "" || url == "" {
		return fmt.Errorf("configure_flatpak_remote: name/url required")
	}
	if e.flatpakBootstrapDeferred() {
		fmt.Printf("WARNING: configure_flatpak_remote: target root has no /etc/resolv.conf (bootstrap) — flatpak remote %q deferred to first post-boot apply\n", name)
		return nil
	}
	if out, err := e.chrootShOut(fmt.Sprintf("flatpak remote-add --if-not-exists %s %s", name, url)); err != nil {
		return fmt.Errorf("configure_flatpak_remote %s: %s", name, strings.TrimSpace(out))
	}
	// remotes are per-instance: user-scope installs need it in the user's
	// own instance too.
	for _, u := range strList(act, "users") {
		if out, err := e.chrootShOut(fmt.Sprintf("su - %s -c \"flatpak remote-add --user --if-not-exists %s %s\"", u, name, url)); err != nil {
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
	if e.flatpakBootstrapDeferred() {
		fmt.Printf("WARNING: install_flatpak: target root has no /etc/resolv.conf (bootstrap) — %d flatpak app(s) deferred to first post-boot apply\n", len(ids))
		return nil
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
