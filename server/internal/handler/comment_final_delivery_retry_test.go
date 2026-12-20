package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// A retry is a new execution of the delegation. Its first result must be
// accepted even when the previous attempt posted a result before disconnecting.
func TestFinalDeliveryOnProviderRetry(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	for _, tc := range []struct {
		name        string
		parentFinal bool
	}{
		{"parent posted progress", false},
		{"parent posted a final result", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			runtime := dbfx.Runtime(t, "delivery retry")
			issue := dbfx.Issue(t, "Review after reconnect", testutil.Cols{"status": "in_review"})
			lead := dbfx.Agent(t, "Coordinator", runtime)
			worker := dbfx.Agent(t, "Reviewer", runtime)
			source := dbfx.Task(t, lead, testutil.Cols{
				"issue_id": issue, "runtime_id": runtime, "status": "completed",
				"accountable_user_id": testUserID, "originator_user_id": testUserID,
			})
			parent := dbfx.Task(t, worker, testutil.Cols{
				"issue_id": issue, "runtime_id": runtime, "status": "running",
				"accountable_user_id": testUserID, "originator_user_id": testUserID,
				"delegated_from_task_id": source, "originator_source": "delegation",
				"attempt": 1, "max_attempts": 2,
			})
			dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issue)
			dbfx.Cleanup(t, "DELETE FROM comment WHERE issue_id=$1", issue)
			seedDupRacePR(t, issue, 999847)
			dbfx.Exec(t, "UPDATE agent_task_queue SET context=jsonb_build_object('head_sha',$2::text) WHERE id=$1", parent, dupRaceHeadB)

			post := func(id, key, content string, final bool, want int) {
				t.Helper()
				req := newRequest(http.MethodPost, "/api/issues/"+issue+"/comments", map[string]any{
					"content": content, "final_delivery": final,
				})
				req.Header.Set("X-Agent-ID", worker)
				req.Header.Set("X-Task-ID", id)
				req.Header.Set("Idempotency-Key", key)
				u := parseUUID(testUserID)
				req = req.WithContext(middleware.WithTaskRun(req.Context(), middleware.NewTaskRun(u, u, u, u)))
				testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", issue)).Want(want)
			}
			post(parent, newCommentIdempotencyKey(t), "First report", tc.parentFinal, http.StatusCreated)
			if _, err := testHandler.TaskService.FailTask(ctx, parseUUID(parent), "connection reset", "", "", "", "agent_error.provider_network", false, "", ""); err != nil {
				t.Fatal(err)
			}
			var retry string
			dbfx.QueryRow(t, `
				SELECT id FROM agent_task_queue
				WHERE retry_of_task_id=$1 AND status='queued' AND delegated_from_task_id=$2
			`, parent, source).Scan(&retry)
			claim := postBatchClaim(t, testWorkspaceID, []string{runtime}, 1)
			var batch struct {
				Tasks []daemon.Task `json:"tasks"`
			}
			if err := json.Unmarshal(claim.Body.Bytes(), &batch); err != nil || len(batch.Tasks) != 1 || batch.Tasks[0].ID != retry {
				t.Fatalf("expected a claim for the retry, got %d tasks (HTTP %d, error %v)", len(batch.Tasks), claim.Code, err)
			}
			task := batch.Tasks[0]
			if !strings.Contains(daemon.BuildPrompt(task, "codex"), "--final-delivery") {
				t.Fatal("retry was not offered final delivery")
			}
			generation, err := time.Parse(time.RFC3339Nano, task.DispatchedAt)
			if err != nil {
				t.Fatal(err)
			}
			testutil.Call(t, testHandler.StartTask, startClaimRequest(retry, runtime, generation)).Want(http.StatusOK)
			key := newCommentIdempotencyKey(t)
			post(retry, key, "Updated report", true, http.StatusCreated)
			post(retry, key, "Updated report", true, http.StatusOK)
			post(retry, newCommentIdempotencyKey(t), "Another report", true, http.StatusConflict)
			if n := dbfx.Count(t, `SELECT count(*) FROM comment WHERE source_task_id=$1 AND author_type='agent'`, retry); n != 1 {
				t.Fatalf("retry posted %d results, want one", n)
			}
			for id, want := range map[string]bool{parent: tc.parentFinal, retry: true} {
				if n := dbfx.Count(t, `
					SELECT count(*) FROM agent_task_queue q
					JOIN comment c ON c.source_task_id=q.id
					WHERE q.id=$1 AND q.context->>'head_sha'=$2
					  AND q.context->'final_delivery'->>'comment_id'=c.id::text
				`, id, dupRaceHeadB); (n == 1) != want {
					t.Fatalf("task %s has %d matching receipts, expected final delivery: %t", id, n, want)
				}
			}
			if _, err := testHandler.TaskService.FailTask(ctx, parseUUID(retry), "unexpected EOF", "", "", "", "agent_error.process_failure", false, "", ""); err != nil {
				t.Fatal(err)
			}
			if n := dbfx.Count(t, `
				SELECT count(*) FROM agent_task_queue
				WHERE delegated_from_task_id=$1 AND trigger_evidence_kind='delegated_failure'
			`, retry); n != 0 {
				t.Fatalf("retry had delivered its own result but queued %d recoveries", n)
			}
		})
	}
}
