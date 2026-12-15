package repocache

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestReview12838PrivateWriterPublishThenRetry(t *testing.T) {
	identityTestEnvironment(t)
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "enable preserves effective common values", true: "repair preserves newly published private values"}[enabled], func(t *testing.T) {
			bare := newBareWithWorktreeKeys(t, enabled, "true", "true")
			common := filepath.Join(bare, "config")
			private := filepath.Join(bare, "config.worktree")
			lock := private + ".lock"
			commonBefore, err := os.ReadFile(common)
			if err != nil {
				t.Fatal(err)
			}
			privateBefore, err := os.ReadFile(private)
			if err != nil {
				t.Fatal(err)
			}
			// Hold the same pending file Git publishes when its config write ends.
			if err := os.WriteFile(lock, privateBefore, 0o600); err != nil {
				t.Fatal(err)
			}
			gitIdentityCommand(t, "config", "--file", lock, "core.bare", "false")
			gitIdentityCommand(t, "config", "--file", lock, "user.name", "Concurrent writer")
			pending, err := os.ReadFile(lock)
			if err != nil {
				t.Fatal(err)
			}
			migrate := func() error {
				if enabled {
					return repairWorktreeConfigContext(context.Background(), bare)
				}
				return enableWorktreeConfigContext(context.Background(), bare)
			}
			if err := migrate(); err == nil {
				t.Fatal("migration ignored the private config writer")
			}
			for path, want := range map[string][]byte{common: commonBefore, private: privateBefore, lock: pending} {
				if got, err := os.ReadFile(path); err != nil || string(got) != string(want) {
					t.Fatalf("failed migration changed %s: %v", filepath.Base(path), err)
				}
			}
			if _, err := os.Stat(common + ".lock"); !os.IsNotExist(err) {
				t.Fatalf("common lock remains after rollback: %v", err)
			}
			if err := os.Rename(lock, private); err != nil {
				t.Fatal(err)
			}
			if err := migrate(); err != nil {
				t.Fatalf("retry after the writer publishes: %v", err)
			}
			wantBare := "true"
			if enabled {
				wantBare = "false"
			}
			if got := gitIdentityCommand(t, "-C", bare, "rev-parse", "--is-bare-repository"); got != wantBare {
				t.Fatalf("effective bare value = %q, want %q", got, wantBare)
			}
			if got := gitIdentityCommand(t, "config", "--file", private, "user.name"); got != "Concurrent writer" {
				t.Fatalf("retry lost the writer's unrelated update: %q", got)
			}
			if got := gitIdentityCommand(t, "config", "--file", common, "extensions.worktreeConfig"); got != "true" {
				t.Fatalf("worktree config extension = %q", got)
			}
			for _, key := range worktreeConfigKeys {
				if _, found, err := gitConfigFileValueContext(context.Background(), common, key); err != nil || found {
					t.Fatalf("common %s remains: found=%v, error=%v", key, found, err)
				}
			}
			for _, path := range []string{common + ".lock", lock, lock + ".lock"} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("config lock remains after retry: %v", err)
				}
			}
		})
	}
}
