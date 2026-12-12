package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"omloader/internal/config"
	"omloader/internal/tui"

	"gopkg.in/yaml.v3"
)

// The TUI talks to kvm-vm through the CLI of this very binary (no devd internals linked):
//   omloader kvm addon status | attach | detach     (text)
//   omloader kvm doctor                              (text, "[ok  ] name detail")
//   omloader kvm plan IMAGE                          (text)
//   omloader devd ports --json                       ([]{id,paths,pair,unverified,depth,hub,device,vidpid})
//   omloader devd plan --json --policy all           ({status:{ports:[{id,state,reason,...}]}}, dry-run, read-only)
//   omloader devd learn                              (JSON line per plugged device; read-only uevent listener)
// None of these starts USB forwarding: devd only forwards as a child of a running kvm-vm (kvm run).

// runSelf runs `omloader ARGS...` and returns stdout (stderr is merged only on error text).
func (s *realSvc) runSelf(ctx context.Context, args ...string) ([]byte, error) {
	if s.exec != nil {
		return s.exec(ctx, args...)
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, exe, args...).Output()
}

func (s *realSvc) kvmRoots() []string {
	a := []string{"--images-root", s.imagesRoot, "--snap-root", s.snapRoot}
	if s.cfgPath != "" {
		a = append(a, "-c", s.cfgPath)
	}
	return a
}

var doctorRe = regexp.MustCompile(`^\[(ok|warn|fail)\s*\]\s+(\S+)\s*(.*)$`)

func parseDoctor(out string) []tui.DoctorLine {
	var r []tui.DoctorLine
	for _, l := range strings.Split(out, "\n") {
		if m := doctorRe.FindStringSubmatch(strings.TrimRight(l, "\r")); m != nil {
			r = append(r, tui.DoctorLine{Status: m[1], Name: m[2], Detail: m[3]})
		}
	}
	return r
}

var addonFileRe = regexp.MustCompile(`^file:\s+(.*?)(?: \(([^)]*)\))?$`)

func parseAddon(out string) tui.AddonInfo {
	var a tui.AddonInfo
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "file:"):
			if m := addonFileRe.FindStringSubmatch(l); m != nil && m[1] != "not found" {
				a.File, a.Size = m[1], m[2]
			}
		case strings.HasPrefix(l, "state:"):
			a.State = strings.TrimSpace(strings.TrimPrefix(l, "state:"))
			a.Attached = a.State == "attached"
		case strings.HasPrefix(l, "problem:"):
			a.Problem = strings.TrimSpace(strings.TrimPrefix(l, "problem:"))
		}
	}
	return a
}

// KVMStatus implements tui.KVMService.
func (s *realSvc) KVMStatus() tui.KVMStatus {
	ctx := context.Background()
	var st tui.KVMStatus
	out, err := s.runSelf(ctx, "kvm", "addon", "status")
	if err != nil && len(out) == 0 {
		st.Err = "kvm addon status: " + err.Error()
	}
	st.Addon = parseAddon(string(out))
	out, err = s.runSelf(ctx, "kvm", "doctor") // exit 1 = a check failed; the lines are still printed
	st.Doctor = parseDoctor(string(out))
	if len(st.Doctor) == 0 && err != nil {
		st.Err = "kvm doctor: " + err.Error()
	}
	return st
}

// KVMPlan implements tui.KVMService.
func (s *realSvc) KVMPlan(image string) tui.KVMPlanView {
	v := tui.KVMPlanView{Display: "local"}
	out, err := s.runSelf(context.Background(), append([]string{"kvm", "plan", image}, s.kvmRoots()...)...)
	for _, l := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			v.Lines = append(v.Lines, l)
		}
	}
	if err != nil {
		v.Err = "kvm plan failed: " + err.Error()
	}
	if c, err := s.cfg(); err == nil {
		if c.KVM.Display.Mode != "" {
			v.Display = c.KVM.Display.Mode
		}
		if res, err := config.Load(s.cfgPath, filepath.Join(s.imageDir(image), "image.yaml")); err == nil && res.Image != nil {
			if m := res.Image.KVMOrDefault().Display.Mode; m != "" {
				v.Display = m
			}
		}
	}
	return v
}

// KVMAddon implements tui.KVMService (attach|detach streamed to w).
func (s *realSvc) KVMAddon(ctx context.Context, attach bool, w io.Writer) error {
	verb := "detach"
	if attach {
		verb = "attach"
	}
	if s.exec != nil {
		out, err := s.exec(ctx, "kvm", "addon", verb)
		w.Write(out)
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, exe, "kvm", "addon", verb)
	cmd.Stdout, cmd.Stderr = w, w
	return cmd.Run()
}

func machineID() string {
	b, _ := os.ReadFile("/sys/class/dmi/id/product_uuid")
	return strings.TrimSpace(string(b))
}

type portJSON struct {
	ID         string   `json:"id"`
	Paths      []string `json:"paths"`
	Pair       string   `json:"pair"`
	Unverified bool     `json:"unverified"`
	Depth      int      `json:"depth"`
	Device     string   `json:"device"`
	VIDPID     string   `json:"vidpid"`
}

type planJSON struct {
	Status struct {
		Ports []struct {
			ID        string   `json:"id"`
			State     string   `json:"state"`
			Reason    string   `json:"reason"`
			HostPorts []string `json:"hostports"`
		} `json:"ports"`
	} `json:"status"`
}

// mergePorts joins `devd ports --json` with `devd plan --json --policy all` and the port table / exclude list of this machine.
func mergePorts(ports []portJSON, plan planJSON, table []config.KVMPortEntry, excludes []string) tui.PortsView {
	var v tui.PortsView
	v.Excludes = excludes
	for _, e := range table {
		v.Table = append(v.Table, tui.PortEntry{Name: e.Name, HostPorts: e.HostPorts, GuestSlot: e.GuestSlot, OptOut: e.OptOut})
	}
	inEx := func(paths []string) bool {
		for _, p := range paths {
			for _, x := range excludes {
				if p == x {
					return true
				}
			}
		}
		return false
	}
	for _, p := range ports {
		r := tui.PortRow{ID: p.ID, Paths: p.Paths, Pair: p.Pair, Unverified: p.Unverified, Depth: p.Depth, Device: p.Device, VIDPID: p.VIDPID, State: "empty"}
		if p.Device != "" {
			r.State = "connected"
		}
		for _, pp := range plan.Status.Ports {
			if pp.ID == p.ID || len(pp.HostPorts) > 0 && pp.HostPorts[0] == p.ID {
				r.State, r.Reason = pp.State, pp.Reason
				break
			}
		}
		r.OptOut = r.State == "optout" || inEx(p.Paths)
		r.AllFwd = r.State != "excluded" && r.State != "optout" && !r.OptOut
		for _, e := range table {
			for _, h := range e.HostPorts {
				for _, x := range p.Paths {
					if h == x {
						r.InTable, r.TableName, r.OptOut = true, e.Name, e.OptOut
					}
				}
			}
		}
		r.TableFwd = r.InTable && !r.OptOut && r.State != "excluded"
		v.Rows = append(v.Rows, r)
	}
	return v
}

// Ports implements tui.KVMService (read-only: sysfs scan + boot.yaml).
func (s *realSvc) Ports() (tui.PortsView, error) {
	ctx := context.Background()
	out, err := s.runSelf(ctx, "devd", "ports", "--json")
	if err != nil {
		return tui.PortsView{}, fmt.Errorf("devd ports: %w", err)
	}
	var ports []portJSON
	if err := json.Unmarshal(out, &ports); err != nil {
		return tui.PortsView{}, fmt.Errorf("devd ports: %w", err)
	}
	var plan planJSON
	if out, err := s.runSelf(ctx, "devd", "plan", "--json", "--policy", "all"); err == nil {
		_ = json.Unmarshal(out, &plan)
	}
	mid := machineID()
	var table []config.KVMPortEntry
	var excludes []string
	policy := "all"
	if c, err := s.cfg(); err == nil {
		policy, table, excludes = config.ResolvePortsPolicy(config.KVMImage{}, c.KVM, mid)
	}
	v := mergePorts(ports, plan, table, excludes)
	v.MachineID, v.Policy = mid, policy
	v.Excludes = excludes
	if s.cfgPath == "" {
		v.MachineID = "" // no boot.yaml to write
		v.Notes = append(v.Notes, "no config file (-c): the port table cannot be saved")
	}
	for i := range v.Rows { // under policy table only listed ports forward
		if policy != "table" {
			v.Rows[i].TableFwd = false
		}
	}
	return v, nil
}

// PortsLearn implements tui.KVMService.
func (s *realSvc) PortsLearn(ctx context.Context) (<-chan tui.PortFound, error) {
	ch := make(chan tui.PortFound, 1)
	feed := func(r io.Reader) {
		defer close(ch)
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			var j struct {
				Connector  string   `json:"connector"`
				Paths      []string `json:"paths"`
				Pair       string   `json:"pair"`
				Unverified bool     `json:"unverified"`
				Device     string   `json:"device"`
				VIDPID     string   `json:"vidpid"`
				Speed      string   `json:"speed"`
			}
			if json.Unmarshal(sc.Bytes(), &j) != nil {
				continue
			}
			select {
			case ch <- tui.PortFound{Connector: j.Connector, Paths: j.Paths, Pair: j.Pair, Unverified: j.Unverified, Device: j.Device, VIDPID: j.VIDPID, Speed: j.Speed}:
			case <-ctx.Done():
				return
			}
		}
	}
	if s.learnReader != nil { // tests
		go feed(s.learnReader(ctx))
		return ch, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, exe, "devd", "learn")
	pr, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() { feed(pr); cmd.Process.Kill(); cmd.Wait() }()
	return ch, nil
}

// SavePorts writes this machine's port config into the global config file (-c), atomically (tmp + rename), keeping the
// rest of the file (comments included). Under policy "all" it writes kvm.ports.excludes.<machineID> (the opt-out list);
// under "table" it writes kvm.ports.tables.<machineID>.
func (s *realSvc) SavePorts(mid, policy string, entries []tui.PortEntry, excludes []string) error {
	if s.cfgPath == "" || mid == "" {
		return fmt.Errorf("no config file or machine id: cannot save the port config")
	}
	if policy != "all" {
		tbl := make([]config.KVMPortEntry, 0, len(entries))
		for _, e := range entries {
			tbl = append(tbl, config.KVMPortEntry{Name: e.Name, HostPorts: e.HostPorts, GuestSlot: e.GuestSlot, OptOut: e.OptOut})
		}
		return writePortConfig(s.cfgPath, mid, "tables", tbl)
	}
	return writePortConfig(s.cfgPath, mid, "excludes", excludes)
}

func mapGet(n *yaml.Node, key string, create bool) *yaml.Node {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	if !create {
		return nil
	}
	v := &yaml.Node{Kind: yaml.MappingNode}
	n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, v)
	return v
}

func writePortConfig(path, mid, key string, value any) error {
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var doc yaml.Node
	if len(raw) > 0 {
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	if doc.Kind == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("%s: top level must be a mapping", path)
	}
	ports := mapGet(mapGet(root, "kvm", true), "ports", true)
	byMid := mapGet(ports, key, true)
	if byMid.Kind != yaml.MappingNode {
		return fmt.Errorf("%s: kvm.ports.%s is not a mapping", path, key)
	}
	var seq yaml.Node
	if err := seq.Encode(value); err != nil {
		return err
	}
	empty := false
	switch v := value.(type) {
	case []config.KVMPortEntry:
		empty = len(v) == 0
	case []string:
		empty = len(v) == 0
	}
	if empty {
		seq = yaml.Node{Kind: yaml.SequenceNode}
	}
	if old := mapGet(byMid, mid, false); old != nil {
		*old = seq
	} else {
		byMid.Content = append(byMid.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: mid}, &seq)
	}
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return err
	}
	enc.Close()
	mode := os.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), mode); err != nil {
		return err
	}
	if _, err := config.Load(tmp, ""); err != nil { // never replace the file with something that does not load
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// kvmExitNote is the one-line result shown on the first TUI frame after a kvm-vm returned. It prefers the launcher's
// durable result file (ResultPath contract; the run dir may be cleaned before qemu.log is read) and falls back to
// rc from RunBoot + the tail of qemu.log when that file is missing.
func kvmExitNote(image string, rc int, runRoot string) (string, bool) {
	if b, err := os.ReadFile(filepath.Join(runRoot, image, "result")); err == nil {
		line := strings.TrimSpace(string(b))
		switch {
		case line == "ok":
			return fmt.Sprintf(tui.L.KVM.NoteStopped, image), false
		case strings.HasPrefix(line, "fail "):
			msg := fmt.Sprintf(tui.L.KVM.NoteFailed, image, 1)
			if rest := strings.TrimSpace(strings.TrimPrefix(line, "fail ")); rest != "" {
				if i := strings.Index(rest, ": "); i >= 0 {
					if reason := strings.TrimSpace(rest[i+2:]); reason != "" {
						msg += ": " + reason
					}
				}
			}
			return msg, true
		}
	}
	// fallback: rc from RunBoot, reason from the tail of qemu.log when it failed
	if rc == 0 {
		return fmt.Sprintf(tui.L.KVM.NoteStopped, image), false
	}
	msg := fmt.Sprintf(tui.L.KVM.NoteFailed, image, rc)
	if b, err := os.ReadFile(filepath.Join(runRoot, image, "qemu.log")); err == nil {
		ls := strings.Split(strings.TrimSpace(string(b)), "\n")
		if l := strings.TrimSpace(ls[len(ls)-1]); l != "" {
			msg += ": " + l
		}
	}
	return msg, true
}

var _ tui.KVMService = (*realSvc)(nil)
