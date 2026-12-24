package wslvm

import (
	"io"
	"net/http"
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

func TestServeSeed(t *testing.T) {
	srv, err := ServeSeed("127.0.0.1:0", Seed{InstanceID: "i-1", Hostname: "h"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	for path, want := range map[string]string{"/user-data": "#cloud-config", "/meta-data": "instance-id: i-1", "/vendor-data": ""} {
		resp, err := http.Get("http://" + srv.Addr + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(b), want) {
			t.Errorf("%s: %d %q", path, resp.StatusCode, b)
		}
	}
	if resp, _ := http.Get("http://" + srv.Addr + "/nope"); resp.StatusCode != 404 {
		t.Error("unknown path must 404")
	}
}

func TestArgsSeedAndPassword(t *testing.T) {
	a, err := (Config{Name: "x", Disk: "/d", Vars: "/v", SeedURL: "http://10.0.2.2:8140/", VNCPasswordFile: "/run/x/pw"}).Args()
	if err != nil {
		t.Fatal(err)
	}
	j := " " + strings.Join(a, " ") + " "
	for _, w := range []string{" -smbios type=1,serial=ds=nocloud-net;s=http://10.0.2.2:8140/ ", " -object secret,id=vncpw,file=/run/x/pw ", ",websocket=on,password-secret=vncpw "} {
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
