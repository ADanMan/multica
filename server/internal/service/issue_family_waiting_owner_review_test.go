package service

import (
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"testing"
)

func TestIssueFamilyWaitingOwnerAdmission(t *testing.T) {
	for _, status := range []string{"dispatched", "running", "waiting_local_directory"} {
		t.Run(status, func(t *testing.T) {
			f, s, parent, agent := wakeFixture(t)
			ctx := t.Context()
			f.Exec(t, "UPDATE agent SET max_concurrent_tasks=3 WHERE id=$1", agent)
			squad := f.Squad(t, "Review", agent)
			child := f.Issue(t, "Child", testutil.Cols{"parent_issue_id": parent, "assignee_type": "squad", "assignee_id": squad})
			f.Exec(t, "UPDATE issue SET assignee_type='agent',assignee_id=$2 WHERE id=$1", parent, agent)
			f.Cleanup(t, "DELETE FROM issue_child_event WHERE parent_id=$1", parent)
			initial := status
			if status == "waiting_local_directory" {
				initial = "dispatched"
			}
			childRun := f.Task(t, agent, testutil.Cols{"issue_id": child, "runtime_id": testutil.Raw("(SELECT runtime_id FROM agent WHERE id='" + agent + "')"), "is_leader_task": true, "squad_id": squad, "status": initial, "dispatched_at": testutil.Raw("now()"), "originator_user_id": f.UserID, "accountable_user_id": f.UserID})
			childID := parseTestUUID(t, childRun)
			if status == "waiting_local_directory" {
				if _, err := s.Tasks.MarkTaskWaitingLocalDirectory(ctx, childID, "Synthetic directory lock"); err != nil {
					t.Fatal(err)
				}
			}
			w := wakeCreate(t, f, s, parent, WakeupInput{AgentID: agent, Kind: "event", EventTypes: []string{"comment.created"}, Instruction: "Check the same release"})
			f.Comment(t, util.UUIDToString(parent), "build finished")
			wakeDispatch(t, s, w)
			rule, err := f.q.LocklessWakeup(ctx, w.ID)
			if err != nil {
				t.Fatal(err)
			}
			wait, err := f.q.GetAgentTask(ctx, rule.LastTaskID)
			if err != nil {
				t.Fatal(err)
			}
			if wait.Status != "deferred" {
				claimed, err := s.Tasks.ClaimTaskForRuntime(ctx, wait.RuntimeID)
				if err != nil {
					t.Fatal(err)
				}
				if claimed == nil || claimed.ID != wait.ID {
					t.Fatalf("expected parent claim, got %+v", claimed)
				}
				if _, err := s.Tasks.StartTaskForClaim(ctx, db.LockAgentTaskStartClaimParams{ID: claimed.ID, RuntimeID: claimed.RuntimeID, DispatchedAt: claimed.DispatchedAt}); err != nil {
					t.Fatal(err)
				}
				original, err := f.q.GetAgentTask(ctx, childID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Tasks.StartTaskForClaim(ctx, db.LockAgentTaskStartClaimParams{ID: original.ID, RuntimeID: original.RuntimeID, DispatchedAt: original.DispatchedAt}); err != nil {
					t.Fatal(err)
				}
				running := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE id IN ($1,$2) AND status='running'", childID, wait.ID)
				t.Fatalf("parent wakeup was %s while child owner %s; both claimed tasks now running=%d, want deferred parent", wait.Status, status, running)
			}
		})
	}
}
