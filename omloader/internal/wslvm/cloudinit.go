package wslvm

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// The first-boot wizard of a VM (hostname, timezone, locale, keymap, account) reaches the guest through
// cloud-init's NoCloud data source: the guest fetches user-data / meta-data over QEMU's user-mode network
// from a tiny HTTP server run by the loader (the guest sees the host's loopback as 10.0.2.2). Images without
// cloud-init simply ignore it.

// SeedHost is the host as seen from a guest behind QEMU user-mode networking.
const SeedHost = "10.0.2.2"

// SeedPort is the loopback port of the seed server of instance index.
func SeedPort(index int) int { return 8140 + index }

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

// SeedHandler serves the NoCloud files.
func SeedHandler(s Seed) http.Handler {
	mux := http.NewServeMux()
	text := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprint(w, body)
		}
	}
	mux.HandleFunc("/user-data", text(s.UserData()))
	mux.HandleFunc("/meta-data", text(s.MetaData()))
	mux.HandleFunc("/vendor-data", text(""))
	return mux
}

// SeedServer is the running HTTP server.
type SeedServer struct {
	Addr string
	srv  *http.Server
}

// ServeSeed listens on addr (loopback) and serves the seed in the background.
func ServeSeed(addr string, s Seed) (*SeedServer, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	ss := &SeedServer{Addr: ln.Addr().String(), srv: &http.Server{Handler: SeedHandler(s)}}
	go ss.srv.Serve(ln)
	return ss, nil
}

// Close stops the server.
func (s *SeedServer) Close() error { return s.srv.Close() }
