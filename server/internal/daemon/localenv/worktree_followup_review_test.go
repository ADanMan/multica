//go:build !windows

package localenv

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

func TestFollowupForkWhilePreviewPinsConversationBranch(t *testing.T) {
	f := newWorktreeFixture(t, "24h")
	fixtureWrite(t, filepath.Join(f.wt.Path, "delivered.txt"), "first delivery\n")
	preview := f.start("web")
	first, err := f.m.FinalizeWorktree(f.wt)
	if err != nil || first.RetainedWorktree == nil {
		t.Fatalf("retain first preview: %+v %v", first, err)
	}
	firstTip := fixtureGit(t, f.repo, "rev-parse", first.Branch)
	f.present(preview)

	params := f.params
	params.EnvRoot = t.TempDir()
	params.TaskID = "11112222-3333-4444-5555-999900001111"
	next, err := execenv.PrepareLocalWorktree(params, f.m.logger)
	if err != nil {
		t.Fatal(err)
	}
	if next.Branch == first.Branch || next.BaseCommit != firstTip {
		t.Fatalf("follow-up must fork the pinned branch at its delivered tip: %+v", next)
	}
	if got, err := os.ReadFile(filepath.Join(next.Path, "delivered.txt")); err != nil || string(got) != "first delivery\n" {
		t.Fatalf("follow-up lost the first delivery: %q %v", got, err)
	}
	fixtureWrite(t, filepath.Join(next.Path, "index.html"), "follow-up page\n")
	fixtureWrite(t, filepath.Join(next.Path, "follow-up.txt"), "second delivery\n")
	second, err := f.m.FinalizeWorktree(next)
	if err != nil || second.RetainedWorktree != nil {
		t.Fatalf("finish independent follow-up: %+v %v", second, err)
	}
	if _, err := os.Lstat(next.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("follow-up checkout not released: %v", err)
	}
	if got := fixtureGit(t, f.repo, "show", second.Branch+":follow-up.txt"); got != "second delivery" {
		t.Fatalf("follow-up branch lost its work: %q", got)
	}
	if got := fixtureGit(t, f.repo, "rev-parse", first.Branch); got != firstTip {
		t.Fatalf("follow-up rewrote the preview branch: %s", got)
	}
	// The first server still serves its original files and installed dependencies.
	f.present(preview)
	state := fixtureGit(t, f.repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/multica/local-state/")
	secondTip := fixtureGit(t, f.repo, "rev-parse", second.Branch)
	f.stop("web")
	f.removed()
	if got := fixtureGit(t, f.repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/multica/local-state/"); got != state {
		t.Fatalf("releasing the old preview rewrote the latest conversation state: %s", got)
	}
	if got := fixtureGit(t, f.repo, "rev-parse", second.Branch); got != secondTip {
		t.Fatalf("releasing the old preview changed the newer delivery: %s", got)
	}
	if got := fixtureGit(t, f.repo, "rev-parse", first.Branch); got != firstTip {
		t.Fatalf("releasing the old preview changed its delivered branch: %s", got)
	}

	params.EnvRoot = t.TempDir()
	params.TaskID = "11112222-3333-4444-5555-999900002222"
	continued, err := execenv.PrepareLocalWorktree(params, f.m.logger)
	if err != nil {
		t.Fatal(err)
	}
	if !continued.Continued || continued.Branch != first.Branch || continued.BaseCommit != firstTip {
		t.Fatalf("next turn did not resume the canonical conversation branch: %+v", continued)
	}
	// Busy-branch forks are delivered independently and do not replace the
	// canonical conversation record, including after the preview is stopped.
	if _, err := os.Stat(filepath.Join(continued.Path, "follow-up.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fallback delivery unexpectedly entered the canonical branch: %v", err)
	}
	if got := fixtureGit(t, f.repo, "show", second.Branch+":follow-up.txt"); got != "second delivery" {
		t.Fatalf("independent fork delivery was lost: %q", got)
	}
	if _, err := f.m.FinalizeWorktree(continued); err != nil {
		t.Fatal(err)
	}
}
