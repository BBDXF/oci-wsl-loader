package kvm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fixCPU struct{ pkg, core int }

// mkHost writes a synthetic sysfs/procfs tree.
func mkHost(t *testing.T, cpus []fixCPU, memTotalKiB, memAvailKiB int, extra map[string]string) string {
	t.Helper()
	root := t.TempDir()
	w := func(rel, s string) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(s+"\n"), 0o644)
	}
	for i, c := range cpus {
		w(fmt.Sprintf("sys/devices/system/cpu/cpu%d/topology/physical_package_id", i), fmt.Sprint(c.pkg))
		w(fmt.Sprintf("sys/devices/system/cpu/cpu%d/topology/core_id", i), fmt.Sprint(c.core))
	}
	w("proc/meminfo", fmt.Sprintf("MemTotal: %d kB\nMemFree: 1 kB\nMemAvailable: %d kB", memTotalKiB, memAvailKiB))
	for k, v := range extra {
		w(k, v)
	}
	return root
}

func smt(cores, tpc, pkg int) []fixCPU {
	var out []fixCPU
	for t := 0; t < tpc; t++ {
		for c := 0; c < cores; c++ {
			out = append(out, fixCPU{pkg, c})
		}
	}
	return out
}

func detect(t *testing.T, cpus []fixCPU, totalGiB, availGiB int, extra map[string]string) Detected {
	d, err := Detect(mkHost(t, cpus, totalGiB<<20, availGiB<<20, extra))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDetect(t *testing.T) {
	d := detect(t, smt(4, 2, 0), 16, 15, nil)
	if d.Threads != 8 || d.Cores != 4 || d.Sockets != 1 || d.MemTotalMiB != 16384 || d.MemAvailMiB != 15360 || d.PCoreThreads != 0 {
		t.Fatalf("%+v", d)
	}
	d = detect(t, append(smt(8, 2, 0)[:16:16], smt(8, 1, 0)...)[:16], 32, 30, map[string]string{
		"sys/devices/cpu_core/cpus": "0-11", "sys/devices/cpu_atom/cpus": "12-15"})
	if d.PCoreThreads != 12 {
		t.Fatalf("hybrid: %+v", d)
	}
	d = detect(t, append(smt(2, 1, 0), smt(2, 1, 1)...), 8, 7, nil)
	if d.Sockets != 2 || d.Cores != 4 {
		t.Fatalf("2 sockets: %+v", d)
	}
	// cpu_capacity fallback
	cpus := smt(4, 1, 0)
	x := map[string]string{}
	for i := range cpus {
		c := "1024"
		if i >= 2 {
			c = "512"
		}
		x[fmt.Sprintf("sys/devices/system/cpu/cpu%d/cpu_capacity", i)] = c
	}
	if d = detect(t, cpus, 8, 7, x); d.PCoreThreads != 2 {
		t.Fatalf("capacity: %+v", d)
	}
	// no sysfs: /proc/cpuinfo
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "proc"), 0o755)
	os.WriteFile(filepath.Join(root, "proc/cpuinfo"), []byte("processor : 0\nprocessor : 1\n"), 0o644)
	if d, err := Detect(root); err != nil || d.Threads != 2 {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestParseCPUList(t *testing.T) {
	if g := fmt.Sprint(ParseCPUList("0-2,5,7-8")); g != "[0 1 2 5 7 8]" {
		t.Fatal(g)
	}
}

func TestMakePlanGolden(t *testing.T) {
	auto := ResourceCfg{ReserveThreads: -1}
	cases := []struct {
		name string
		d    Detected
		c    ResourceCfg
		x    PlanExtra
		want string // vcpus/sockets/cores/threads/mem
		note string // substring expected in notes ("" = none)
		err  string
	}{
		{"4C8T 16G", Detected{Threads: 8, Cores: 4, Sockets: 1, MemTotalMiB: 16384, MemAvailMiB: 15360}, auto, PlanExtra{}, "6/1/3/2/13312", "", ""},
		{"4C8T 16G gui", Detected{Threads: 8, Cores: 4, Sockets: 1, MemTotalMiB: 16384, MemAvailMiB: 15360}, auto, PlanExtra{GUI: true}, "6/1/3/2/13312", "", ""},
		{"8C16T hybrid P-only", Detected{Threads: 24, Cores: 16, Sockets: 1, PCoreThreads: 16, MemTotalMiB: 32768, MemAvailMiB: 31000}, auto, PlanExtra{}, "16/1/8/2/29696", "hybrid", ""},
		{"2 CCD 16C32T", Detected{Threads: 32, Cores: 16, Sockets: 1, MemTotalMiB: 65536, MemAvailMiB: 63000}, auto, PlanExtra{}, "30/1/15/2/61440", "", ""},
		{"dual socket", Detected{Threads: 32, Cores: 16, Sockets: 2, MemTotalMiB: 65536, MemAvailMiB: 63000}, auto, PlanExtra{}, "30/1/15/2/61440", "", ""},
		{"dual socket full", Detected{Threads: 32, Cores: 16, Sockets: 2, MemTotalMiB: 65536, MemAvailMiB: 63000}, ResourceCfg{ReserveThreads: 0}, PlanExtra{}, "32/2/8/2/61440", "all host threads", ""},
		{"8G low mem", Detected{Threads: 8, Cores: 4, Sockets: 1, MemTotalMiB: 8192, MemAvailMiB: 7500}, auto, PlanExtra{ToRAMMiB: 400}, "6/1/3/2/5120", "", ""},
		{"odd threads", Detected{Threads: 6, Cores: 6, Sockets: 1, MemTotalMiB: 8192, MemAvailMiB: 8000}, auto, PlanExtra{}, "5/1/5/1/6144", "", ""},
		{"1 cpu", Detected{Threads: 1, Cores: 1, Sockets: 1, MemTotalMiB: 4096, MemAvailMiB: 3900}, auto, PlanExtra{}, "1/1/1/1/2048", "nothing is reserved", ""},
		{"vcpus clamp", Detected{Threads: 8, Cores: 4, Sockets: 1, MemTotalMiB: 16384, MemAvailMiB: 15360}, ResourceCfg{VCPUs: 12, ReserveThreads: -1}, PlanExtra{}, "6/1/3/2/13312", "clamped 12 -> 6", ""},
		{"vcpus strict", Detected{Threads: 8, Cores: 4, Sockets: 1, MemTotalMiB: 16384, MemAvailMiB: 15360}, ResourceCfg{VCPUs: 12, ReserveThreads: -1}, PlanExtra{Strict: true}, "", "", "strict"},
		{"explicit mem ok", Detected{Threads: 8, Cores: 4, Sockets: 1, MemTotalMiB: 16384, MemAvailMiB: 15360}, ResourceCfg{MemMiB: 4096, ReserveThreads: -1}, PlanExtra{}, "6/1/3/2/4096", "", ""},
		{"mem clamp", Detected{Threads: 8, Cores: 4, Sockets: 1, MemTotalMiB: 8192, MemAvailMiB: 7500}, ResourceCfg{MemMiB: 16384, ReserveThreads: -1}, PlanExtra{}, "6/1/3/2/6144", "memory clamped", ""},
		{"mem strict", Detected{Threads: 8, Cores: 4, Sockets: 1, MemTotalMiB: 8192, MemAvailMiB: 7500}, ResourceCfg{MemMiB: 16384, ReserveThreads: -1}, PlanExtra{Strict: true}, "", "", "strict"},
		{"too little mem", Detected{Threads: 4, Cores: 2, Sockets: 1, MemTotalMiB: 2048, MemAvailMiB: 1500}, auto, PlanExtra{}, "", "", "not enough memory"},
		{"explicit topology", Detected{Threads: 16, Cores: 8, Sockets: 1, MemTotalMiB: 32768, MemAvailMiB: 31000}, ResourceCfg{VCPUs: 8, ReserveThreads: -1}, PlanExtra{Sockets: 1, Cores: 8, Threads: 1}, "8/1/8/1/29696", "", ""},
		{"bad topology", Detected{Threads: 16, Cores: 8, Sockets: 1, MemTotalMiB: 32768, MemAvailMiB: 31000}, ResourceCfg{VCPUs: 8, ReserveThreads: -1}, PlanExtra{Cores: 3, Threads: 2}, "8/1/4/2/29696", "does not match", ""},
	}
	for _, tc := range cases {
		p, err := MakePlanX(tc.d, tc.c, tc.x)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: err=%v", tc.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		got := fmt.Sprintf("%d/%d/%d/%d/%d", p.VCPUs, p.Sockets, p.Cores, p.Threads, p.MemMiB)
		if got != tc.want {
			t.Errorf("%s: got %s want %s (%v)", tc.name, got, tc.want, p.Notes)
		}
		all := strings.Join(p.Notes, "|")
		if tc.note == "" && all != "" || !strings.Contains(all, tc.note) {
			t.Errorf("%s: notes %q want %q", tc.name, all, tc.note)
		}
		if p.Governor != "performance" {
			t.Errorf("%s: governor %q", tc.name, p.Governor)
		}
	}
	if p := MakePlan(Detected{Threads: 8, Cores: 4, Sockets: 1, MemAvailMiB: 15360}, auto); p.VCPUs != 6 {
		t.Fatal(p)
	}
}
