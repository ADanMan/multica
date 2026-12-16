package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
)

func TestPublicMCPPinnedCommentsPreserveSmallIssue(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	fx := dbfx.New(testPool, testWorkspaceID, testUserID)
	slug := "mcp-pins-" + uuid.NewString()[:8]
	fx.WorkspaceID = fx.Workspace(t, "Pinned comment budget", slug)
	fx.Member(t, fx.WorkspaceID, fx.UserID, "owner")
	issueID := fx.Issue(t, "Small pinned issue", dbfx.Cols{"description": "Short description."})
	fx.Cleanup(t, `DELETE FROM comment WHERE workspace_id=$1`, fx.WorkspaceID)
	fx.Cleanup(t, `DELETE FROM activity_log WHERE workspace_id=$1`, fx.WorkspaceID)
	fx.Cleanup(t, `DELETE FROM mcp_call_log WHERE workspace_id=$1`, fx.WorkspaceID)

	request := func(method, path string, body any) map[string]any {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, testServer.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("X-Workspace-ID", fx.WorkspaceID)
		req.Header.Set("Content-Type", "application/json")
		resp, err := testServer.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			t.Fatalf("%s %s: HTTP %d", method, path, resp.StatusCode)
		}
		var result map[string]any
		if resp.StatusCode != http.StatusNoContent {
			if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	var pinIDs []string
	for range 2 {
		comment := request(http.MethodPost, "/api/issues/"+issueID+"/comments", map[string]any{"content": strings.Repeat("p", 32000)})
		id, ok := comment["id"].(string)
		if !ok || id == "" {
			t.Fatal("comment creation returned no ID")
		}
		request(http.MethodPost, "/api/comments/"+id+"/pin", nil)
		pinIDs = append(pinIDs, id)
	}
	issue := request(http.MethodGet, "/api/issues/"+issueID+"?include=pinned_comments", nil)
	pins, _ := issue["pinned_comments"].([]any)
	if len(pins) != 2 || issue["description"] != "Short description." {
		t.Fatal("REST issue did not retain the short description and both pins")
	}
	for _, raw := range pins {
		if len(raw.(map[string]any)["content"].(string)) != 32000 {
			t.Fatal("REST shortened a pinned comment")
		}
	}
	t.Log("REST accepted and pinned two 32,000-character comments on a short issue")

	pinsPresent := true
	pat := mintScopedPATDirect(t, fx.UserID, []string{auth.PATScopeMCPRead}, fx.WorkspaceID)
	call := func(t *testing.T, args map[string]any) {
		t.Helper()
		args["issue"] = issueID
		raw, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "get_issue", "arguments": args},
		})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, testServer.URL+"/w/"+slug+"/mcp", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+pat)
		req.Header.Set("Content-Type", "application/json")
		resp, err := testServer.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("MCP HTTP %d: %v", resp.StatusCode, err)
		}
		var envelope struct {
			Result struct {
				IsError bool
				Content []struct{ Text string }
			}
		}
		if err := json.Unmarshal(data, &envelope); err != nil || len(envelope.Result.Content) != 1 {
			t.Fatalf("unexpected MCP envelope: %v", err)
		}
		text := envelope.Result.Content[0].Text
		if len(text) > 60000 || !json.Valid([]byte(text)) || envelope.Result.IsError {
			t.Fatalf("small issue unreadable: bytes=%d valid=%t isError=%t", len(text), json.Valid([]byte(text)), envelope.Result.IsError)
		}
		var payload struct {
			Issue           struct{ ID, Description string }
			PinnedComments  []struct{ ID, Content string } `json:"pinned_comments"`
			Truncated       bool                           `json:"truncated"`
			TruncatedFields []string                       `json:"truncated_fields"`
		}
		if err := json.Unmarshal([]byte(text), &payload); err != nil || payload.Issue.ID != issueID || payload.Issue.Description != "Short description." {
			t.Fatalf("small issue lost from MCP result: %v", err)
		}

		if pinsPresent && args["include_comments"] != false {
			if len(payload.PinnedComments) != len(pinIDs) || !payload.Truncated {
				t.Fatal("large pins lost their identities or truncation marker")
			}
			seen := map[string]bool{}
			for _, pin := range payload.PinnedComments {
				if pin.Content == "" {
					t.Fatal("pin preview is empty")
				}
				seen[pin.ID] = true
			}
			for _, id := range pinIDs {
				if !seen[id] {
					t.Fatal("pin ID lost")
				}
			}
			marked := false
			for _, field := range payload.TruncatedFields {
				marked = marked || field == "pinned_comments"
			}
			if !marked {
				t.Fatal("shortened pins lack truncated_fields metadata")
			}
		}
		t.Logf("read small issue: %d bytes, %d pin previews, truncated=%t", len(text), len(payload.PinnedComments), payload.Truncated)
	}
	t.Run("large pins default view", func(t *testing.T) { call(t, map[string]any{}) })
	t.Run("large pins expanded thread", func(t *testing.T) { call(t, map[string]any{"thread_id": pinIDs[0]}) })
	t.Run("comments disabled control", func(t *testing.T) { call(t, map[string]any{"include_comments": false}) })
	for _, id := range pinIDs {
		request(http.MethodDelete, "/api/comments/"+id+"/pin", nil)
	}
	pinsPresent = false
	t.Run("unpinned control", func(t *testing.T) { call(t, map[string]any{}) })
}
