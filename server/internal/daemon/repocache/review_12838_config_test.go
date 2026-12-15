package repocache

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Exercise the repair through real Git repositories, including private main
// worktree values and another writer's lockfile.
func TestReview12838RepairPreservesPrivateValues(t *testing.T) {
	identityTestEnvironment(t)
	for _, private := range []bool{false, true} {
		t.Run(map[bool]string{false: "move common values", true: "keep private values"}[private], func(t *testing.T) {
			f := newExistingCheckoutFixture(t, false)
			bare := f.cache.Lookup("ws-1", f.source)
			common := filepath.Join(bare, "config")
			mainConfig := filepath.Join(bare, "config.worktree")
			gitIdentityCommand(t, "config", "--file", common, "extensions.worktreeConfig", "true")
			commonTree := filepath.Join(t.TempDir(), "common tree")
			gitIdentityCommand(t, "config", "--file", common, "core.worktree", commonTree)
			wantTree := commonTree
			if private {
				wantTree = filepath.Join(t.TempDir(), "private tree")
				gitIdentityCommand(t, "config", "--file", mainConfig, "core.bare", "true")
				gitIdentityCommand(t, "config", "--file", mainConfig, "core.worktree", wantTree)
			}
			if err := repairWorktreeConfigContext(context.Background(), bare); err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{"core.bare": "true", "core.worktree": wantTree} {
				if got := gitIdentityCommand(t, "config", "--file", mainConfig, "--get", key); got != want {
					t.Fatalf("private %s = %q, want %q", key, got, want)
				}
				if _, err := runGitCombinedOutput("config", "--file", common, "--get", key); err == nil {
					t.Fatalf("common %s remains after repair", key)
				}
			}
			result := f.checkout(t, firstTaskID, false)
			if got := gitIdentityCommand(t, "-C", result.Path, "rev-parse", "--show-toplevel"); !sameResolvedPath(got, result.Path) {
				t.Fatalf("checkout root = %q, want %q", got, result.Path)
			}
		})
	}
}

func TestReview12838RepairRespectsCommonLock(t *testing.T) {
	identityTestEnvironment(t)
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled extension stays untouched", true: "repair retries after writer releases lock"}[enabled], func(t *testing.T) {
			f := newExistingCheckoutFixture(t, false)
			bare := f.cache.Lookup("ws-1", f.source)
			common := filepath.Join(bare, "config")
			if enabled {
				gitIdentityCommand(t, "config", "--file", common, "extensions.worktreeConfig", "true")
			}
			before, err := os.ReadFile(common)
			if err != nil {
				t.Fatal(err)
			}
			lock := common + ".lock"
			if err := os.WriteFile(lock, []byte("other writer\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			err = repairWorktreeConfigContext(context.Background(), bare)
			if (err != nil) != enabled {
				t.Fatalf("repair error = %v, want error %v", err, enabled)
			}
			after, readErr := os.ReadFile(common)
			if readErr != nil || string(after) != string(before) {
				t.Fatalf("common config changed while locked: %v", readErr)
			}
			if got, err := os.ReadFile(lock); err != nil || string(got) != "other writer\n" {
				t.Fatalf("other writer's lock changed: %q, %v", got, err)
			}
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}
			if err := repairWorktreeConfigContext(context.Background(), bare); err != nil {
				t.Fatal(err)
			}
			if !enabled {
				after, err := os.ReadFile(common)
				if err != nil || string(after) != string(before) {
					t.Fatalf("repair enabled or changed an unused extension: %v", err)
				}
			}
		})
	}
}
