package wslvm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeedUserData(t *testing.T) {
	s := Seed{InstanceID: "vm-1-abc", Hostname: "vm-1", Timezone: "Asia/Shanghai", Locale: "en_US.UTF-8", Keymap: "us", RootPassword: "Oci123",
		Users: []SeedUser{{Name: "oci", Password: "O'ci 123", Sudo: true, SSHKeys: []string{"ssh-ed25519 AAAA me@pc"}}}}
	ud := s.UserData()
	for _, w := range []string{"#cloud-config\n", "hostname: 'vm-1'", "manage_etc_hosts: true", "timezone: 'Asia/Shanghai'", "locale: 'en_US.UTF-8'", "layout: 'us'",
		"ssh_pwauth: true", "- name: 'oci'", "sudo: 'ALL=(ALL) NOPASSWD:ALL'", "plain_text_passwd: 'O''ci 123'", "- 'ssh-ed25519 AAAA me@pc'", "root:Oci123"} {
		if !strings.Contains(ud, w) {
			t.Errorf("user-data lacks %q:\n%s", w, ud)
		}
	}
	if strings.Contains(ud, "default") {
		t.Error("the distro's default user must not be created")
	}
	if md := s.MetaData(); !strings.Contains(md, "instance-id: vm-1-abc") || !strings.Contains(md, "local-hostname: vm-1") {
		t.Errorf("meta-data: %s", md)
	}
	if empty := (Seed{}).UserData(); strings.Contains(empty, "users:") || strings.Contains(empty, "chpasswd") {
		t.Errorf("an empty seed configures nothing:\n%s", empty)
	}
}

func TestWriteDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cidata")
	if err := (Seed{InstanceID: "i-1", Hostname: "h"}).WriteDir(dir); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"user-data": "#cloud-config", "meta-data": "instance-id: i-1", "vendor-data": "", "network-config": "dhcp4: true"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}
}

func TestArgsSeedAndPassword(t *testing.T) {
	a, err := (Config{Name: "x", Disk: "/d", Vars: "/v", SeedDir: "/run/x/cidata", VNCPasswordFile: "/run/x/pw"}).Args()
	if err != nil {
		t.Fatal(err)
	}
	j := " " + strings.Join(a, " ") + " "
	for _, w := range []string{" -blockdev driver=vvfat,node-name=cidata,dir=/run/x/cidata,label=CIDATA,fat-type=16,read-only=on -device scsi-hd,bus=scsi0.0,drive=cidata ", " -object secret,id=vncpw,file=/run/x/pw ", ",websocket=on,password-secret=vncpw "} {
		if !strings.Contains(j, w) {
			t.Errorf("args lack %q:\n%s", w, j)
		}
	}
	a, _ = (Config{Name: "x", Disk: "/d", Vars: "/v", Display: DisplaySpice, VNCPasswordFile: "/p"}).Args()
	if j := strings.Join(a, " "); !strings.Contains(j, "password-secret=vncpw") || strings.Contains(j, "disable-ticketing") {
		t.Errorf("spice with password: %s", j)
	}
}

func TestUserDataMasksIncusAgent(t *testing.T) {
	if ud := (Seed{InstanceID: "i"}).UserData(); !strings.Contains(ud, "bootcmd:") || !strings.Contains(ud, "mask --now incus-agent.service") {
		t.Fatalf("incus-agent must be masked:\n%s", ud)
	}
}

func TestUserDataBashShell(t *testing.T) {
	ud := Seed{InstanceID: "i", Users: []SeedUser{{Name: "oci"}, {Name: "x", Shell: "/bin/zsh"}}}.UserData()
	if !strings.Contains(ud, "runcmd:") || !strings.Contains(ud, "for u in oci;") {
		t.Fatalf("the default-shell account must get bash, the one with its own shell must not:\n%s", ud)
	}
}

func TestArgsWindowDisplay(t *testing.T) {
	a, err := (Config{Name: "x", Disk: "/d", Vars: "/v", Display: DisplayWindow, VNCPasswordFile: "/p"}).Args()
	if err != nil {
		t.Fatal(err)
	}
	j := " " + strings.Join(a, " ") + " "
	for _, w := range []string{" -display sdl,gl=off,window-close=on ", " -device VGA,vgamem_mb=32 ", ",websocket=on,password-secret=vncpw "} {
		if !strings.Contains(j, w) {
			t.Errorf("args lack %q:\n%s", w, j)
		}
	}
}
