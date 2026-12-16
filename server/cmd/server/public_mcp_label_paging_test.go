package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/auth"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
)

func TestPublicMCPIssueLabelsBeyondFirstPage(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	fx := dbfx.New(testPool, testWorkspaceID, testUserID)
	slug := "mcp-label-pages-" + uuid.NewString()[:8]
	wsID := fx.Workspace(t, "MCP label pages", slug)
	fx.Member(t, wsID, fx.UserID, "owner")
	fx.WorkspaceID = wsID
	issueID := fx.Issue(t, "Label pagination round trip")
	labelIDs := make([]string, 105)
	for i := range labelIDs {
		labelIDs[i] = fx.Insert(t, "issue_label", dbfx.Cols{
			"workspace_id": wsID, "resource_type": "issue",
			"name": fmt.Sprintf("Label %03d", i), "color": "#336699",
		})
	}
	fx.InsertNoID(t, "issue_to_label", dbfx.Cols{
		"issue_id": issueID, "label_id": labelIDs[0],
	}, "issue_id = $1 AND label_id = $2", issueID, labelIDs[0])
	// The test attaches and detaches the target; cleanup also covers a failure
	// between those operations without touching another fixture's links.
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), "DELETE FROM issue_to_label WHERE issue_id = $1 AND label_id = $2", issueID, labelIDs[104])
	})
	token := mintScopedPATDirect(t, fx.UserID, []string{auth.PATScopeMCPRead, auth.PATScopeMCPWrite}, wsID)
	requestID := 0
	call := func(tool string, args map[string]any) map[string]any {
		t.Helper()
		requestID++
		body, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": requestID, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": args},
		})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, testServer.URL+"/w/"+slug+"/mcp", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := testServer.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var envelope struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK || envelope.Result.IsError || len(envelope.Result.Content) != 1 {
			t.Fatalf("%s: HTTP %d, result %+v", tool, resp.StatusCode, envelope.Result)
		}
		var result map[string]any
		if err := json.Unmarshal([]byte(envelope.Result.Content[0].Text), &result); err != nil {
			t.Fatal(err)
		}
		if result["workspace"] != slug {
			t.Fatalf("%s workspace = %v, want %s", tool, result["workspace"], slug)
		}
		return result
	}

	seen := make(map[string]bool)
	for offset := 0; offset < len(labelIDs); {
		page := call("list_labels", map[string]any{"offset": offset})
		labels, ok := page["labels"].([]any)
		if !ok || len(labels) != min(100, len(labelIDs)-offset) || page["total"] != float64(len(labelIDs)) {
			t.Fatalf("unexpected label page at %d: %v", offset, page)
		}
		for _, item := range labels {
			label := item.(map[string]any)
			id := label["id"].(string)
			if id != labelIDs[offset] || seen[id] || len(label) != 3 {
				t.Fatalf("label at %d = %v, duplicate=%v", offset, label, seen[id])
			}
			seen[id] = true
			offset++
		}
		if offset < len(labelIDs) {
			if page["next_offset"] != float64(offset) || page["truncated"] != true {
				t.Fatalf("missing next page at %d: %v", offset, page)
			}
		} else if _, more := page["next_offset"]; more || page["truncated"] != false {
			t.Fatalf("unexpected next page: %v", page)
		}
	}

	revision := func() int64 {
		t.Helper()
		var value int64
		fx.QueryRow(t, "SELECT revision FROM issue WHERE id = $1", issueID).Scan(&value)
		return value
	}
	before := revision()
	args := map[string]any{"issue": issueID, "label": " label 104 "}
	for step, tool := range []string{"attach_label", "detach_label"} {
		result := call(tool, args)
		wantRevision := before + int64(step) + 1
		if result["label_id"] != labelIDs[104] || result["issue_revision"] != float64(wantRevision) || revision() != wantRevision {
			t.Fatalf("%s receipt does not match stored revision: %v", tool, result)
		}
		retry := call(tool, args)
		if _, changed := retry["issue_revision"]; changed || revision() != wantRevision {
			t.Fatalf("idempotent %s retry changed revision: %v", tool, retry)
		}
		links := fx.Count(t, "SELECT count(*) FROM issue_to_label WHERE issue_id = $1", issueID)
		if links != 2-step {
			t.Fatalf("%s left %d issue links, want %d", tool, links, 2-step)
		}
	}
	remaining := call("list_labels", map[string]any{"issue": issueID})["labels"].([]any)
	if len(remaining) != 1 || remaining[0].(map[string]any)["id"] != labelIDs[0] {
		t.Fatalf("unrelated issue label changed: %v", remaining)
	}
	var name string
	fx.QueryRow(t, "SELECT name FROM issue_label WHERE id = $1 AND workspace_id = $2", labelIDs[104], wsID).Scan(&name)
	if name != "Label 104" {
		t.Fatalf("detaching changed the workspace label: %q", name)
	}
}
