package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #94: configure_network renders NM keyfiles. Static addressing, interface
// binding and the DHCP default are pinned here — NM silently rejects
// malformed keyfiles, so the exact keyfile syntax is the contract.

func netTestExecutor(t *testing.T) (*executor, string) {
	t.Helper()
	chroot := t.TempDir()
	e := &executor{
		secrets: map[string]string{"wifi.home.psk": "s3cret"},
		s:       &system{chroot: chroot},
	}
	return e, chroot
}

func writeConn(t *testing.T, chroot, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(chroot,
		"/etc/NetworkManager/system-connections", name+".nmconnection"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestConfigureNetworkStaticV4(t *testing.T) {
	e, chroot := netTestExecutor(t)
	act := map[string]any{"connections": []any{map[string]any{
		"name": "wired", "type": "ethernet",
		"match": map[string]any{"name": "eth0"},
		"ipv4": map[string]any{
			"addresses": []any{"10.0.0.5/24", "10.0.0.6/24"},
			"gateway":   "10.0.0.1",
			"dns":       []any{"1.1.1.1", "8.8.8.8"},
			"domains":   []any{"lab"},
		},
	}}}
	if err := e.configureNetwork(act); err != nil {
		t.Fatal(err)
	}
	got := writeConn(t, chroot, "wired")
	for _, want := range []string{
		"interface-name=eth0",
		"[ipv4]\nmethod=manual",
		"address1=10.0.0.5/24",
		"address2=10.0.0.6/24",
		"gateway=10.0.0.1",
		"dns=1.1.1.1;8.8.8.8;",
		"dns-search=lab;",
		"[ipv6]\nmethod=auto", // untouched family stays DHCP
	} {
		if !strings.Contains(got, want) {
			t.Errorf("keyfile missing %q:\n%s", want, got)
		}
	}
	st, err := os.Stat(filepath.Join(chroot,
		"/etc/NetworkManager/system-connections/wired.nmconnection"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("keyfile mode = %v, want 0600", st.Mode().Perm())
	}
}

func TestConfigureNetworkStaticV6(t *testing.T) {
	e, chroot := netTestExecutor(t)
	act := map[string]any{"connections": []any{map[string]any{
		"name": "wired", "type": "ethernet",
		"ipv6": map[string]any{
			"addresses": []any{"fd00::5/64"},
			"gateway":   "fd00::1",
		},
	}}}
	if err := e.configureNetwork(act); err != nil {
		t.Fatal(err)
	}
	got := writeConn(t, chroot, "wired")
	for _, want := range []string{
		"[ipv6]\nmethod=manual",
		"address1=fd00::5/64",
		"gateway=fd00::1",
		"[ipv4]\nmethod=auto", // untouched family stays DHCP
	} {
		if !strings.Contains(got, want) {
			t.Errorf("keyfile missing %q:\n%s", want, got)
		}
	}
}

func TestConfigureNetworkMacBinding(t *testing.T) {
	e, chroot := netTestExecutor(t)
	act := map[string]any{"connections": []any{map[string]any{
		"name": "wired", "type": "ethernet",
		"match": map[string]any{"mac": "00:11:22:33:44:55"},
	}}}
	if err := e.configureNetwork(act); err != nil {
		t.Fatal(err)
	}
	got := writeConn(t, chroot, "wired")
	for _, want := range []string{"[802-3-ethernet]", "mac-address=00:11:22:33:44:55"} {
		if !strings.Contains(got, want) {
			t.Errorf("keyfile missing %q:\n%s", want, got)
		}
	}
}

func TestConfigureNetworkEthernetDHCPUnchanged(t *testing.T) {
	e, chroot := netTestExecutor(t)
	act := map[string]any{"connections": []any{map[string]any{
		"name": "wired", "type": "ethernet",
	}}}
	if err := e.configureNetwork(act); err != nil {
		t.Fatal(err)
	}
	got := writeConn(t, chroot, "wired")
	want := "[connection]\nid=wired\nuuid=" + connUUID("wired") +
		"\ntype=802-3-ethernet\n\n[ipv4]\nmethod=auto\n\n[ipv6]\nmethod=auto\n"
	if got != want {
		t.Errorf("ethernet DHCP keyfile changed:\n--- got ---\n%q\n--- want ---\n%q", got, want)
	}
}

func TestConfigureNetworkDHCPUnchanged(t *testing.T) {
	e, chroot := netTestExecutor(t)
	act := map[string]any{"connections": []any{map[string]any{
		"name": "home", "type": "wifi", "ssid": "homecloud",
		"psk": map[string]any{"secret": "wifi.home.psk"},
	}}}
	if err := e.configureNetwork(act); err != nil {
		t.Fatal(err)
	}
	got := writeConn(t, chroot, "home")
	uuid := connUUID("home")
	want := "[connection]\nid=home\nuuid=" + uuid +
		"\ntype=802-11-wireless\n\n[ipv4]\nmethod=auto\n\n[ipv6]\nmethod=auto\n" +
		"\n[wifi]\nssid=homecloud\nmode=infrastructure\n\n" +
		"[wifi-security]\nkey-mgmt=wpa-psk\npsk=s3cret\n"
	if got != want {
		t.Errorf("DHCP keyfile changed:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}
