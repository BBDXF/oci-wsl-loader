package boot

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The shutdown sync script must be valid sh, accept both in-kernel NTFS driver names, and clear the exFAT dirty flag
// itself when the remount read-only is refused (kernels >= 6.14 no longer clear it on sync).
func TestSyncScriptSyntaxAndExfatClear(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	script := fmt.Sprintf(syncScript, "/bin/sh")
	sp := filepath.Join(dir, "sync.sh")
	os.WriteFile(sp, []byte(script), 0o755)
	if out, err := exec.Command(sh, "-n", sp).CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v %s", err, out)
	}
	for _, want := range []string{"ntfs3", "exfat dirty flag cleared", "/proc/filesystems"} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q", want)
		}
	}
	// run the exFAT clearing snippet against a fake boot sector (flags 0x0003 = dirty + active fat)
	dev := filepath.Join(dir, "dev")
	b := make([]byte, 512)
	b[106] = 3
	os.WriteFile(dev, b, 0o644)
	i := strings.Index(script, `set -- $($B dd if=$dev`)
	j := strings.Index(script, "      fi\n    fi\n    echo")
	if !strings.Contains(script, "LAST RESORT") || !strings.Contains(script, "LO -d") {
		t.Fatal("loop detach / last-resort guard missing")
	}
	if i < 0 || j < 0 {
		t.Fatal("snippet not found")
	}
	snip := "B=; dev=" + dev + "\nD=\n" + script[i:j] + "      fi\n"
	if out, err := exec.Command(sh, "-c", snip).CombinedOutput(); err != nil {
		t.Fatalf("snippet: %v %s", err, out)
	}
	got, _ := os.ReadFile(dev)
	if got[106] != 1 || got[107] != 0 || len(got) != 512 {
		t.Fatalf("flags after clear = %v %v (len %d), want 1 0", got[106], got[107], len(got))
	}
}
