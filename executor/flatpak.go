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

func (e *executor) configureFlatpakRemote(act map[string]any) error {
	name, url := field(act, "name"), field(act, "url")
	if name == "" || url == "" {
		return fmt.Errorf("configure_flatpak_remote: name/url required")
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
