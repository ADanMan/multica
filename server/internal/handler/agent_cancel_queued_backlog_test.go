package handler

import (
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestCancelQueuedAgentTasksFromLargeSnapshot(t *testing.T) {
	runtimeID := dbfx.Runtime(t, "large queue runtime")
	agentID := dbfx.Agent(t, "large queue agent", runtimeID)
	const backlog = 501
	for range backlog {
		issueID := dbfx.Issue(t, "queued work")
		dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "issue_id": issueID})
	}
	running := dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "status": "running"})
	chat := dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "chat_session_id": dbfx.ChatSession(t, agentID)})

	var snapshot []AgentTaskResponse
	testutil.Call(t, testHandler.ListWorkspaceAgentTaskSnapshot, newRequest(http.MethodGet, "/api/agent-task-snapshot", nil)).Want(http.StatusOK).JSON(&snapshot)
	var ids []string
	for _, task := range snapshot {
		if task.AgentID == agentID && task.Status == "queued" && task.ChatSessionID == "" {
			ids = append(ids, task.ID)
		}
	}
	if len(ids) != backlog {
		t.Fatalf("snapshot selected %d runs; want entire %d-run backlog", len(ids), backlog)
	}
	newlyQueued := dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID})
	path := "/api/agents/" + agentID + "/cancel-queued-tasks"
	req := withURLParam(newRequest(http.MethodPost, path, map[string]any{"task_ids": ids}), "id", agentID)
	var result cancelQueuedAgentTasksResponse
	testutil.Call(t, testHandler.CancelQueuedAgentTasks, req).Want(http.StatusOK).JSON(&result)
	if result.Cancelled != backlog || result.Skipped != 0 {
		t.Fatalf("cancel result=%+v; want %d cancelled and zero skipped", result, backlog)
	}
	for _, id := range ids {
		task, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(id))
		if err != nil || task.Status != "cancelled" || !task.CompletedAt.Valid {
			t.Fatalf("selected run %s not retained as cancelled: status=%q completed=%t error=%v", id, task.Status, task.CompletedAt.Valid, err)
		}
	}
	for id, want := range map[string]string{running: "running", chat: "queued", newlyQueued: "queued"} {
		task, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(id))
		if err != nil || task.Status != want {
			t.Errorf("unselected run %s: status=%q error=%v; want %q", id, task.Status, err, want)
		}
	}
}
