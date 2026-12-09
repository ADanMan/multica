package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPruneClaudeOrphanSessionsPreservesHyphenatedSibling(t *testing.T) {
	base := t.TempDir()
	workspacesRoot := filepath.Join(base, "workspaces")
	claudeDir := filepath.Join(base, "claude")
	outsideCwd := filepath.Join(base, "workspaces-personal", "repo")
	if err := os.MkdirAll(outsideCwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(workspacesRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := now.Add(-20 * 24 * time.Hour)
	makeTranscript := func(cwd string) string {
		dir := filepath.Join(claudeDir, "projects", encodeTranscriptCwd(cwd))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "session.jsonl")
		if err := os.WriteFile(file, []byte("{\"type\":\"user\"}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{file, dir} {
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	outsideTranscript := makeTranscript(outsideCwd)
	orphanTranscript := makeTranscript(filepath.Join(workspacesRoot, "ws", "gone", "workdir", "repo"))
	PruneClaudeOrphanSessions(context.Background(), claudeDir, workspacesRoot, nil,
		14*24*time.Hour, time.Hour, now, 100, nil)
	if _, err := os.Stat(outsideTranscript); err != nil {
		t.Errorf("unrelated existing project transcript must survive: %v", err)
	}
	if _, err := os.Stat(orphanTranscript); !os.IsNotExist(err) {
		t.Errorf("eligible orphan must be reclaimed: %v", err)
	}
}
