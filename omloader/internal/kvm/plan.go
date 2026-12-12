package kvm

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ---- host detection (reads a sysfs/procfs tree below root; "" = "/") ----

var cpuDirRe = regexp.MustCompile(`^cpu[0-9]+$`)

// Detect probes the host: sockets/cores/threads from /sys/devices/system/cpu/cpuN/topology, Intel hybrid P-core threads
// from /sys/devices/cpu_core/cpus (⚠ best effort: else cpu_capacity, else /proc/cpuinfo "processor" count), memory from
// /proc/meminfo.
func Detect(root string) (Detected, error) {
	if root == "" {
		root = "/"
	}
	var d Detected
	cpuRoot := filepath.Join(root, "sys/devices/system/cpu")
	ents, _ := os.ReadDir(cpuRoot)
	type key struct{ pkg, core string }
	cores, pkgs := map[key]bool{}, map[string]bool{}
	caps := map[int]int{}
	for _, e := range ents {
		if !cpuDirRe.MatchString(e.Name()) {
			continue
		}
		n, _ := strconv.Atoi(strings.TrimPrefix(e.Name(), "cpu"))
		if b, err := os.ReadFile(filepath.Join(cpuRoot, e.Name(), "online")); err == nil && strings.TrimSpace(string(b)) == "0" {
			continue
		}
		d.Threads++
		pkg := readTrim(filepath.Join(cpuRoot, e.Name(), "topology/physical_package_id"))
		core := readTrim(filepath.Join(cpuRoot, e.Name(), "topology/core_id"))
		if core == "" { // no topology: every thread is its own core
			core = e.Name()
		}
		pkgs[pkg], cores[key{pkg, core}] = true, true
		if c, err := strconv.Atoi(readTrim(filepath.Join(cpuRoot, e.Name(), "cpu_capacity"))); err == nil {
			caps[n] = c
		}
	}
	if d.Threads == 0 { // no sysfs: count /proc/cpuinfo processors
		if f, err := os.Open(filepath.Join(root, "proc/cpuinfo")); err == nil {
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				if strings.HasPrefix(sc.Text(), "processor") {
					d.Threads++
				}
			}
			f.Close()
		}
		d.Cores, d.Sockets = d.Threads, 1
	} else {
		d.Cores, d.Sockets = len(cores), len(pkgs)
	}
	if d.Threads == 0 {
		return d, fmt.Errorf("cannot detect host CPUs below %s", root)
	}
	if l := readTrim(filepath.Join(root, "sys/devices/cpu_core/cpus")); l != "" && readTrim(filepath.Join(root, "sys/devices/cpu_atom/cpus")) != "" {
		d.PCoreThreads = len(ParseCPUList(l))
	} else if len(caps) > 0 { // ARM-style capacity: only treat as hybrid when capacities differ
		max, min := 0, 1<<30
		for _, c := range caps {
			if c > max {
				max = c
			}
			if c < min {
				min = c
			}
		}
		if max > min {
			for _, c := range caps {
				if c == max {
					d.PCoreThreads++
				}
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(root, "proc/meminfo")); err == nil {
		for _, ln := range strings.Split(string(b), "\n") {
			f := strings.Fields(ln)
			if len(f) < 2 {
				continue
			}
			v, _ := strconv.Atoi(f[1])
			switch f[0] {
			case "MemTotal:":
				d.MemTotalMiB = v / 1024
			case "MemAvailable:":
				d.MemAvailMiB = v / 1024
			}
		}
	}
	return d, nil
}

func readTrim(p string) string { b, _ := os.ReadFile(p); return strings.TrimSpace(string(b)) }

// ParseCPUList expands "0-3,8,10-11".
func ParseCPUList(s string) []int {
	var out []int
	for _, part := range strings.Split(strings.TrimSpace(s), ",") {
		if part == "" {
			continue
		}
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			continue
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil {
				continue
			}
		}
		for i := a; i <= b; i++ {
			out = append(out, i)
		}
	}
	sort.Ints(out)
	return out
}

// ---- resource planner (pure) ----

// PlanExtra carries the inputs the frozen MakePlan signature has no room for.
type PlanExtra struct {
	Strict                  bool // refuse (instead of clamping) when the request exceeds what the host can give
	Sockets, Cores, Threads int  // explicit guest topology (0 = derive from the host)
	GUI                     bool // local display (cage + SDL): larger host reserve
	ToRAMMiB                int  // RAM already taken by toram copies (tmpfs); MemAvailable normally already excludes it
	AllowHybridE            bool // ⚠ MVP: false = vCPUs only on P-core threads of a hybrid CPU ("p_only")
}

const (
	minGuestMiB   = 1024
	baseOSMiB     = 600
	baseOSGUIMiB  = 800 // ⚠ cage + pixman + SDL (no Mesa): estimate, measure on the target
	qemuFixedMiB  = 300
	qemuPerGiBMiB = 8
	pageCacheMiB  = 128
)

// MakePlan is the contract entry point: MakePlanX with no extras; clamping problems become notes (never an error).
func MakePlan(d Detected, c ResourceCfg) Plan {
	p, _ := MakePlanX(d, c, PlanExtra{})
	return p
}

// MakePlanX resolves vCPUs, topology and memory per design §10.3/§10.4:
//   - reserve_threads auto = one physical core's SMT pair (Threads/Cores); on a hybrid CPU the E-core threads serve as
//     the reserve and the guest gets P-core threads only (⚠ best effort).
//   - vcpus = usable − reserve (min 1); an explicit request above that is clamped (Strict: error).
//   - topology: sockets=1 (host sockets only when vcpus fills them evenly), threads = host SMT width when it divides vcpus, else 1.
//   - memory = (MemAvailable − (base_os + toram + 300 + page_cache)) / (1 + 8/1024), rounded down to 1 GiB, min 1 GiB.
func MakePlanX(d Detected, c ResourceCfg, x PlanExtra) (Plan, error) {
	p := Plan{Governor: c.Governor}
	if p.Governor == "" {
		p.Governor = "performance"
	}
	note := func(f string, a ...any) { p.Notes = append(p.Notes, fmt.Sprintf(f, a...)) }
	if d.Threads < 1 {
		return p, fmt.Errorf("host has no detectable CPU threads")
	}
	cores := d.Cores
	if cores < 1 {
		cores = d.Threads
	}
	smt := d.Threads / cores
	if smt < 1 {
		smt = 1
	}
	usable := d.Threads
	if pc := cores - (d.Threads - d.PCoreThreads); d.PCoreThreads > 0 && d.PCoreThreads < d.Threads && pc > 0 && d.PCoreThreads%pc == 0 {
		smt = d.PCoreThreads / pc // hybrid: P cores carry the SMT pairs, E cores are single-threaded
	}
	hybrid := d.PCoreThreads > 0 && d.PCoreThreads < d.Threads && !x.AllowHybridE
	reserve := c.ReserveThreads
	if reserve < 0 {
		reserve = smt
	}
	if hybrid {
		usable = d.PCoreThreads
		if e := d.Threads - d.PCoreThreads; e >= reserve {
			reserve = 0 // E cores stay with the host
		} else {
			reserve -= e
		}
		note("hybrid CPU: vCPUs use only the %d P-core threads; %d E-core threads stay with the host", d.PCoreThreads, d.Threads-d.PCoreThreads)
	}
	if usable-reserve < 1 {
		note("host has only %d usable thread(s): nothing is reserved for the loader (host I/O will compete with the guest)", usable)
		reserve = 0
	}
	max := usable - reserve
	v := max
	if c.VCPUs > 0 {
		v = c.VCPUs
		if v > max {
			if x.Strict {
				return p, fmt.Errorf("vcpus %d requested but only %d available (%d host threads, %d reserved); strict mode refuses to clamp", c.VCPUs, max, d.Threads, d.Threads-max)
			}
			note("vcpus clamped %d -> %d (host threads %d, reserved %d)", c.VCPUs, max, d.Threads, d.Threads-max)
			v = max
		}
	}
	if v == d.Threads {
		note("all host threads given to the guest: host I/O competes with vCPUs")
	}
	p.VCPUs = v
	// topology
	s, co, t := x.Sockets, x.Cores, x.Threads
	switch {
	case s > 0 || co > 0 || t > 0:
		if s < 1 {
			s = 1
		}
		if t < 1 {
			t = 1
		}
		if co < 1 {
			co = v / (s * t)
		}
		if co < 1 || s*co*t != v {
			note("explicit topology %dx%dx%d does not match %d vCPUs: using host-derived topology", s, co, t, v)
			s, co, t = 0, 0, 0
		}
	}
	if s == 0 {
		s, t = 1, 1
		if smt > 1 && v%smt == 0 {
			t = smt
		}
		if d.Sockets > 1 && v%(d.Sockets*t) == 0 && v >= d.Sockets*t {
			s = d.Sockets
		}
		co = v / (s * t)
	}
	p.Sockets, p.Cores, p.Threads = s, co, t
	// memory
	gui := baseOSMiB
	if x.GUI {
		gui = baseOSGUIMiB
	}
	fixed := gui + x.ToRAMMiB + qemuFixedMiB + pageCacheMiB
	avail := d.MemAvailMiB
	if avail <= 0 {
		avail = d.MemTotalMiB
		note("MemAvailable unknown: using MemTotal")
	}
	room := int(float64(avail-fixed) / (1 + float64(qemuPerGiBMiB)/1024))
	if room < 0 {
		room = 0
	}
	auto := room / 1024 * 1024
	switch {
	case c.MemMiB > 0 && c.MemMiB > auto:
		if x.Strict {
			return p, fmt.Errorf("memory %d MiB requested but at most %d MiB fit (MemAvailable %d MiB, reserve %d MiB); strict mode refuses to clamp", c.MemMiB, auto, avail, fixed)
		}
		if auto < minGuestMiB {
			return p, fmt.Errorf("not enough memory: MemAvailable %d MiB leaves %d MiB for the guest (minimum %d MiB)", avail, auto, minGuestMiB)
		}
		note("memory clamped %d -> %d MiB (MemAvailable %d MiB, host reserve %d MiB)", c.MemMiB, auto, avail, fixed)
		p.MemMiB = auto
	case c.MemMiB > 0:
		p.MemMiB = c.MemMiB
	default:
		if auto < minGuestMiB {
			return p, fmt.Errorf("not enough memory: MemAvailable %d MiB leaves %d MiB for the guest (minimum %d MiB)", avail, auto, minGuestMiB)
		}
		p.MemMiB = auto
	}
	if p.MemMiB < minGuestMiB {
		note("guest memory %d MiB is below the recommended minimum of %d MiB", p.MemMiB, minGuestMiB)
	}
	return p, nil
}

// Format renders the plan for `kvm plan`, `--dry-run` and the TUI panel.
func (p Plan) Format() string {
	var b strings.Builder
	fmt.Fprintf(&b, "vCPUs:    %d (sockets=%d cores=%d threads=%d)\n", p.VCPUs, p.Sockets, p.Cores, p.Threads)
	fmt.Fprintf(&b, "memory:   %d MiB\n", p.MemMiB)
	g := p.Governor
	if g == "" || g == "keep" {
		g = "unchanged"
	}
	fmt.Fprintf(&b, "governor: %s\n", g)
	for _, n := range p.Notes {
		fmt.Fprintf(&b, "note:     %s\n", n)
	}
	return b.String()
}
