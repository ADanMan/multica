package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
)

func TestPublicMCPDescriptionEditsRevisionEndToEnd(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	fx := dbfx.New(testPool, testWorkspaceID, testUserID)
	slug := "mcp-edits-" + uuid.NewString()[:8]
	fx.WorkspaceID = fx.Workspace(t, "MCP description edits", slug)
	fx.Member(t, fx.WorkspaceID, fx.UserID, "owner")
	fx.Cleanup(t, `DELETE FROM mcp_call_log WHERE workspace_id=$1`, fx.WorkspaceID)
	token := mintScopedPATDirect(t, fx.UserID, []string{auth.PATScopeMCPRead, auth.PATScopeMCPWrite}, fx.WorkspaceID)
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	call := func(t *testing.T, args map[string]any) (string, bool) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "update_issue", "arguments": args},
		})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/w/"+slug+"/mcp", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("MCP HTTP status=%d: %s", resp.StatusCode, raw)
		}
		var envelope struct {
			Error  json.RawMessage `json:"error"`
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatalf("decode MCP response: %v", err)
		}
		if len(envelope.Error) != 0 || len(envelope.Result.Content) == 0 {
			t.Fatalf("unexpected MCP response: %s", raw)
		}
		return envelope.Result.Content[0].Text, envelope.Result.IsError
	}

	for _, tc := range []struct {
		name         string
		revision     any
		omitRevision bool
		withStatus   bool
		stale        bool
	}{
		{name: "stale combined write", revision: 1, withStatus: true, stale: true},
		{name: "current combined write", revision: 2, withStatus: true},
		{name: "current edits only", revision: 2},
		{name: "null revision edits only", revision: nil},
		{name: "omitted revision edits only", omitRevision: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := fx.Issue(t, "MCP description fixture", dbfx.Cols{
				"description": "Draft content", "status": "cancelled", "revision": 2,
			})
			args := map[string]any{
				"issue": id,
				"description_edits": []map[string]any{{
					"old_text": "Draft", "new_text": "Ready",
				}},
			}
			if !tc.omitRevision {
				args["expected_revision"] = tc.revision
			}
			if tc.withStatus {
				args["status"] = "in_progress"
			}
			text, isError := call(t, args)
			var description, status string
			var revision int64
			fx.QueryRow(t, `SELECT description,status,revision FROM issue WHERE id=$1`, id).Scan(&description, &status, &revision)
			if tc.stale {
				if description != "Draft content" || status != "cancelled" || revision != 2 {
					t.Errorf("stale MCP write changed issue: description=%q status=%q revision=%d", description, status, revision)
				}
				if !isError || !strings.Contains(text, "(409)") {
					t.Errorf("stale MCP call must report revision conflict: error=%t response=%s", isError, text)
				}
				return
			}
			if isError {
				t.Fatalf("MCP edit failed: %s", text)
			}
			wantStatus, wantRevision := "cancelled", int64(3)
			if tc.withStatus {
				wantStatus, wantRevision = "in_progress", 4
			}
			if description != "Ready content" || status != wantStatus || revision != wantRevision {
				t.Fatalf("MCP result not committed as expected: description=%q status=%q revision=%d; want status=%q revision=%d", description, status, revision, wantStatus, wantRevision)
			}
		})
	}
}
