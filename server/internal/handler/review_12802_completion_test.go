package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// Independent checks use the actual completion handler and stored rows. No
// daemon process or model is involved. Every assertion is fixture-scoped.
func TestReview12802CompletionRouting(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Fatal("PostgreSQL fixture is required")
	}
	for _, name := range []string{"duplicate callbacks", "threaded mention", "note opt out", "existing explicit comment", "missing originator", "pending target coalesces", "nonowner originator"} {
		t.Run(name, func(t *testing.T) {
			author := createHandlerTestAgent(t, "Synthetic completion author", nil)
			target := createHandlerTestAgent(t, "Synthetic completion target", nil)
			issue := dbfx.Issue(t, "Synthetic completion routing", testutil.Cols{
				"status": "in_progress", "assignee_type": "agent", "assignee_id": author,
			})
			cols := testutil.Cols{
				"runtime_id": handlerTestRuntimeID(t), "issue_id": issue,
				"status": "running", "started_at": testutil.Raw("now() - interval '1 minute'"),
				"originator_user_id": testUserID, "accountable_user_id": testUserID,
			}
			want := 1
			expectedHuman := testUserID
			var parent, existing string
			output := fmt.Sprintf("Synthetic result. [@Target](mention://agent/%s) continue.", target)
			switch name {
			case "threaded mention":
				parent = dbfx.Comment(t, issue, "Synthetic parent request", testutil.Cols{
					"author_type": "agent", "author_id": target,
				})
				cols["trigger_comment_id"] = parent
			case "note opt out":
				output = "/note " + output
				want = 0
			case "existing explicit comment":
				dbfx.Comment(t, issue, "Already posted an explicit result", testutil.Cols{
					"author_type": "agent", "author_id": author,
				})
				want = 0
			case "missing originator":
				cols["originator_user_id"], cols["accountable_user_id"] = nil, nil
				dbfx.Exec(t, `UPDATE agent SET permission_mode='private' WHERE id=$1`, target)
				want = 0
			case "pending target coalesces":
				trigger := dbfx.Comment(t, issue, "Initial queued input", testutil.Cols{"created_at": testutil.Raw("now() - interval '2 minutes'")})
				cols["trigger_comment_id"] = trigger
				existing = dbfx.Task(t, target, testutil.Cols{
					"runtime_id": handlerTestRuntimeID(t), "issue_id": issue, "status": "queued",
					"trigger_comment_id": trigger, "originator_user_id": testUserID,
					"accountable_user_id": testUserID,
				})
			case "nonowner originator":
				expectedHuman = handlerWorkspaceMember(t, "completion-human")
				cols["originator_user_id"], cols["accountable_user_id"] = expectedHuman, expectedHuman
			}
			// A running task already received its primary trigger at claim time.
			// An absent receipt would legitimately replay that input on completion.
			if trigger, ok := cols["trigger_comment_id"].(string); ok {
				cols["delivered_comment_ids"] = testutil.Raw(fmt.Sprintf("ARRAY['%s']::uuid[]", trigger))
			}
			task := dbfx.Task(t, author, cols)
			complete := func() *httptest.ResponseRecorder {
				req := newOwnerDaemonRequest("POST", "/api/daemon/tasks/"+task+"/complete", map[string]any{"output": output}).WithContext(t.Context())
				req = withURLParam(req, "taskId", task)
				response := httptest.NewRecorder()
				testHandler.CompleteTask(response, req)
				return response
			}
			if name == "duplicate callbacks" {
				// Drain both callbacks before any assertion or fixture cleanup.
				gate, codes := make(chan struct{}), make(chan int, 2)
				for range 2 {
					go func() { <-gate; codes <- complete().Code }()
				}
				close(gate)
				first, second := <-codes, <-codes
				if first != http.StatusOK || second != http.StatusOK {
					t.Fatalf("completion codes = %d, %d", first, second)
				}
			} else if response := complete(); response.Code != http.StatusOK {
				t.Fatalf("completion returned %d: %s", response.Code, response.Body.String())
			}
			if n := queuedTaskCountForAgentIssue(t, issue, target); n != want {
				t.Fatalf("target queued tasks = %d, want %d", n, want)
			}
			if n := pendingTaskCountForAgentIssue(t, issue, author); n != 0 {
				t.Fatalf("author pending tasks = %d, want 0", n)
			}
			var storedStatus string
			dbfx.QueryRow(t, `SELECT status FROM agent_task_queue WHERE id=$1`, task).Scan(&storedStatus)
			if storedStatus != "completed" {
				t.Fatalf("source status = %s", storedStatus)
			}
			if name == "existing explicit comment" {
				if n := dbfx.Count(t, `SELECT count(*) FROM comment WHERE issue_id=$1 AND source_task_id=$2`, issue, task); n != 0 {
					t.Fatalf("unexpected fallback comments = %d", n)
				}
				return
			}
			var commentID, body string
			dbfx.QueryRow(t, `SELECT id, content FROM comment WHERE issue_id=$1 AND source_task_id=$2 AND type='comment'`, issue, task).Scan(&commentID, &body)
			if body != output {
				t.Fatalf("saved fallback output changed")
			}
			if n := dbfx.Count(t, `SELECT count(*) FROM comment WHERE issue_id=$1 AND source_task_id=$2 AND type='comment'`, issue, task); n != 1 {
				t.Fatalf("fallback comments = %d, want 1", n)
			}
			if parent != "" {
				var got string
				dbfx.QueryRow(t, `SELECT parent_id FROM comment WHERE id=$1`, commentID).Scan(&got)
				if got != parent {
					t.Fatalf("fallback lost exact parent")
				}
			}
			if want == 1 {
				var queuedID, triggerID, originator, accountable string
				dbfx.QueryRow(t, `SELECT id, trigger_comment_id, originator_user_id, accountable_user_id FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND status='queued'`, issue, target).Scan(&queuedID, &triggerID, &originator, &accountable)
				if triggerID != commentID || originator != expectedHuman || accountable != expectedHuman {
					t.Fatalf("queued input or human attribution lost")
				}
				if existing != "" && queuedID != existing {
					t.Fatalf("pending target replaced instead of coalesced")
				}
			}
		})
	}
}
