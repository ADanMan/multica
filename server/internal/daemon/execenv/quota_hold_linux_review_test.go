//go:build linux

package execenv

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestQuotaHoldUtilLinuxSharedHolders(t *testing.T) {
	flock, err := exec.LookPath("flock")
	if err != nil {
		t.Skip("util-linux flock is unavailable")
	}
	version, err := exec.Command(flock, "--version").Output()
	if err != nil || !bytes.Contains(version, []byte("util-linux")) {
		t.Skip("flock is not the util-linux implementation")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "workdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "workdir", quotaHoldMarker)
	start := func() func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		t.Cleanup(cancel)
		cmd := exec.CommandContext(ctx, flock, "--shared", marker, "sh", "-c", "printf ready; cat >/dev/null")
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		stop := sync.OnceFunc(func() {
			_ = stdin.Close()
			if err := cmd.Wait(); err != nil {
				t.Errorf("flock holder exit: %v", err)
			}
		})
		t.Cleanup(stop)
		var ready [5]byte
		if _, err := io.ReadFull(stdout, ready[:]); err != nil || string(ready[:]) != "ready" {
			t.Fatalf("flock holder not ready: %q %v", ready, err)
		}
		return stop
	}
	first := start()
	second := start()
	if !QuotaHoldActive(root) {
		t.Fatal("two util-linux shared holders did not protect the directory")
	}
	first()
	if !QuotaHoldActive(root) {
		t.Fatal("releasing one holder cleared the other holder's protection")
	}
	second()
	if QuotaHoldActive(root) {
		t.Fatal("released shared holders left protection active")
	}
	if data, err := os.ReadFile(marker); err != nil || len(data) != 0 {
		t.Fatalf("marker was removed or changed: %q %v", data, err)
	}
}
