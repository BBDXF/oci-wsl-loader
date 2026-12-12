package kvm

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// RestoreFile is restore.json: host tunings to undo on exit (idempotent; written BEFORE the first change).
type RestoreFile struct {
	Governors map[string]string `json:"governors,omitempty"` // scaling_governor path -> previous value
}

func (e *Env) govPaths() []string {
	m, _ := filepathGlob(e.path("/sys/devices/system/cpu/cpu*/cpufreq/scaling_governor"))
	sort.Strings(m)
	return m
}

func filepathGlob(p string) ([]string, error) { return filepath.Glob(p) }

// SetGovernor records the current governors in restore.json and switches every cpu to want. want "" or "keep" does
// nothing. Failures on single cpus are reported as notes, not errors (some CPUs lack cpufreq in VMs).
func (e *Env) SetGovernor(restorePath, want string) (notes []string, err error) {
	if want == "" || want == "keep" {
		return nil, nil
	}
	rf := RestoreFile{Governors: map[string]string{}}
	var todo []string
	for _, p := range e.govPaths() {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		cur := strings.TrimSpace(string(b))
		if cur != want {
			rf.Governors[p] = cur
			todo = append(todo, p)
		}
	}
	if len(todo) == 0 {
		if len(e.govPaths()) == 0 {
			notes = append(notes, "no cpufreq governor interface: governor left untouched")
		}
		return notes, nil
	}
	if err := writeRestore(restorePath, rf); err != nil {
		return notes, err
	}
	failed := 0
	for _, p := range todo {
		if err := os.WriteFile(p, []byte(want), 0o644); err != nil {
			failed++
			delete(rf.Governors, p)
		}
	}
	if failed > 0 {
		notes = append(notes, fmt.Sprintf("governor %q could not be set on %d cpu(s)", want, failed))
		writeRestore(restorePath, rf)
	}
	return notes, nil
}

func writeRestore(path string, rf RestoreFile) error {
	b, _ := json.MarshalIndent(rf, "", "  ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// RestoreHost undoes restore.json (missing file = nothing to do) and removes it. Safe to call repeatedly.
func (e *Env) RestoreHost(restorePath string) []error {
	b, err := os.ReadFile(restorePath)
	if err != nil {
		return nil
	}
	var rf RestoreFile
	if err := json.Unmarshal(b, &rf); err != nil {
		os.Remove(restorePath)
		return []error{fmt.Errorf("%s: %w", restorePath, err)}
	}
	var errs []error
	for p, v := range rf.Governors {
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) == 0 {
		os.Remove(restorePath)
	}
	return errs
}
