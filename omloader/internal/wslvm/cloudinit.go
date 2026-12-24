package wslvm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The first-boot wizard of a VM (hostname, timezone, locale, keymap, account) reaches the guest through cloud-init's NoCloud data
// source, from a small FAT disk labelled CIDATA that QEMU builds from a directory (Seed.WriteDir, Config.SeedDir). A local disk
// works before the network is up (a network seed did not: the LXD Ubuntu images have no network configuration of their own).
// Images without cloud-init simply ignore it.

// SeedUser is one account to create.
type SeedUser struct {
	Name     string
	Password string // plain text (public by design, like the loader's other default passwords)
	Sudo     bool
	Shell    string // "" = the distro's default shell (Alpine has no /bin/bash)
	SSHKeys  []string
}

// Seed is the cloud-init configuration of one instance.
type Seed struct {
	InstanceID   string // changes => cloud-init runs again (a revert to an earlier snapshot re-runs it anyway)
	Hostname     string
	Timezone     string
	Locale       string
	Keymap       string
	Users        []SeedUser
	RootPassword string
}

// q is a YAML single-quoted scalar.
func q(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// UserData is the #cloud-config document.
func (s Seed) UserData() string {
	var b strings.Builder
	b.WriteString("#cloud-config\n")
	if s.Hostname != "" {
		fmt.Fprintf(&b, "hostname: %s\nmanage_etc_hosts: true\n", q(s.Hostname))
	}
	if s.Timezone != "" {
		fmt.Fprintf(&b, "timezone: %s\n", q(s.Timezone))
	}
	if s.Locale != "" {
		fmt.Fprintf(&b, "locale: %s\n", q(s.Locale))
	}
	if s.Keymap != "" {
		fmt.Fprintf(&b, "keyboard:\n  layout: %s\n", q(s.Keymap))
	}
	b.WriteString("ssh_pwauth: true\n")
	// LXD/Incus VM images ship incus-agent, which needs the Incus-provided agent drive and 9p share; QEMU here has neither, so it
	// would fail and restart every few seconds. Not needed for anything: mask it (a no-op where it does not exist).
	b.WriteString("bootcmd:\n  - [ sh, -c, 'command -v systemctl >/dev/null 2>&1 && systemctl mask --now incus-agent.service lxd-agent.service >/dev/null 2>&1 || true' ]\n")
	if len(s.Users) > 0 {
		b.WriteString("users:\n")
		for _, u := range s.Users {
			fmt.Fprintf(&b, "  - name: %s\n    lock_passwd: false\n", q(u.Name))
			if u.Shell != "" {
				fmt.Fprintf(&b, "    shell: %s\n", q(u.Shell))
			}
			if u.Sudo {
				b.WriteString("    sudo: 'ALL=(ALL) NOPASSWD:ALL'\n")
			}
			if u.Password != "" {
				fmt.Fprintf(&b, "    plain_text_passwd: %s\n", q(u.Password))
			}
			if len(u.SSHKeys) > 0 {
				b.WriteString("    ssh_authorized_keys:\n")
				for _, k := range u.SSHKeys {
					fmt.Fprintf(&b, "      - %s\n", q(k))
				}
			}
		}
	}
	// A cloud-init user without a shell gets /bin/sh; give the accounts bash wherever it exists (Alpine has none).
	var bash []string
	for _, u := range s.Users {
		if u.Shell == "" {
			bash = append(bash, q(u.Name))
		}
	}
	if len(bash) > 0 {
		fmt.Fprintf(&b, "runcmd:\n  - [ sh, -c, 'for u in %s; do [ -x /bin/bash ] && usermod -s /bin/bash \"$u\" || true; done' ]\n", strings.ReplaceAll(strings.Join(bash, " "), "'", ""))
	}
	if s.RootPassword != "" {
		fmt.Fprintf(&b, "chpasswd:\n  expire: false\n  list: |\n    root:%s\n", strings.NewReplacer("\n", "", "\r", "").Replace(s.RootPassword))
	}
	return b.String()
}

// MetaData is the NoCloud meta-data document.
func (s Seed) MetaData() string {
	return fmt.Sprintf("instance-id: %s\nlocal-hostname: %s\n", s.InstanceID, orStr(s.Hostname, "localhost"))
}

func orStr(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// NetworkConfig is the NoCloud network-config: DHCP on every ethernet NIC. Some images (the LXD Ubuntu ones) have no network
// configuration of their own, so without it the guest has no network at all.
const NetworkConfig = "version: 2\nethernets:\n  all:\n    match:\n      name: \"e*\"\n    dhcp4: true\n"

// WriteDir writes the NoCloud files (user-data, meta-data, vendor-data, network-config) into dir. QEMU presents the directory
// to the guest as a small FAT disk labelled CIDATA, which cloud-init finds before the network is up (see Config.SeedDir).
func (s Seed) WriteDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, body := range map[string]string{"user-data": s.UserData(), "meta-data": s.MetaData(), "vendor-data": "", "network-config": NetworkConfig} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}
