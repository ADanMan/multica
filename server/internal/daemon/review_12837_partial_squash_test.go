package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

func TestReview12837PartialSquashKeepsUnpublishedRevert(t *testing.T) {
	for _, mode := range []struct {
		name           string
		isolated, side bool
	}{
		{name: "linked current branch"},
		{name: "isolated current branch", isolated: true},
		{name: "isolated other branch", isolated: true, side: true},
	} {
		for _, earlierLanding := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/earlier standalone landing=%v", mode.name, earlierLanding), func(t *testing.T) {
				remote, bare, cache, checkout := newSquashTestCheckout(t, "ws-review-partial-squash", false, mode.isolated)
				taskBranch := strings.TrimSpace(runGitOutputForGC(t, checkout, "symbolic-ref", "--short", "HEAD"))
				if mode.side {
					runGitForGC(t, checkout, "checkout", "-b", "side")
				}
				commitFileForGC(t, checkout, "a.txt", "A\n", "add A")
				commitFileForGC(t, checkout, "src/shared.go", "package src\n\n// v2\n", "change B")
				if earlierLanding {
					// Another change lands A independently before this PR's squash.
					commitFileForGC(t, remote, "a.txt", "A\n", "land A independently")
				}
				squashMergeIntoRemote(t, remote, checkout)
				if err := cache.Fetch(bare); err != nil {
					t.Fatal(err)
				}
				if mode.isolated {
					runGitForGC(t, checkout, "fetch", "origin")
				}
				// This local follow-up undoes B. Main still contains B, so the
				// follow-up must remain protected even if A landed separately.
				commitFileForGC(t, checkout, "src/shared.go", "package src\n\n// v1\n", "undo B locally")
				if got := runGitOutputForGC(t, checkout, "show", "origin/main:src/shared.go"); got != "package src\n\n// v2\n" {
					t.Fatalf("remote no longer contains B: %q", got)
				}
				if mode.side {
					runGitForGC(t, checkout, "checkout", taskBranch)
				}
				if got := inspectCheckoutGitState(context.Background(), checkout); got != checkoutStateUnpushed {
					t.Errorf("unpublished undo of B classified %s, want unpushed", got)
				}

				// Run the production sweep against only this test's environment.
				d := newGCTestDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"issues":[{"id":"issue1","found":true,"status":"in_progress","category":"started"}]}`))
				}))
				d.cfg.GCTTL = time.Hour
				d.cfg.GCUnchangedCheckoutTTL = time.Hour
				d.cfg.GCArtifactTTL = 0
				d.cfg.GCRepoMaintenanceEnabled = false
				taskDir := createTaskDir(t, d.cfg.WorkspacesRoot, "ws1", "task1", &execenv.GCMeta{
					Kind: execenv.GCKindIssue, WorkspaceID: "ws1", IssueID: "issue1", TaskID: "task1",
					CompletedAt: time.Now().Add(-48 * time.Hour),
				})
				workdir := filepath.Join(taskDir, "workdir")
				if err := os.MkdirAll(workdir, 0o755); err != nil {
					t.Fatal(err)
				}
				moved := filepath.Join(workdir, "repo")
				if mode.isolated {
					if err := os.Rename(checkout, moved); err != nil {
						t.Fatal(err)
					}
				} else {
					runGitForGC(t, bare, "worktree", "move", checkout, moved)
				}
				d.runGC(context.Background())
				if _, err := os.Stat(moved); err != nil {
					t.Fatalf("GC removed checkout holding an unpublished undo: %v", err)
				}
			})
		}
	}
}
