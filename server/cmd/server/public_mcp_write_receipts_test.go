package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
)

func TestPublicMCPOversizedIssueWriteReceipts(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	fx := dbfx.New(testPool, testWorkspaceID, testUserID)
	slug := "mcp-receipts-" + uuid.NewString()[:8]
	fx.WorkspaceID = fx.Workspace(t, "MCP write receipts", slug)
	fx.Member(t, fx.WorkspaceID, fx.UserID, "owner")
	for _, query := range []string{
		`DELETE FROM issue WHERE workspace_id=$1`,
		`DELETE FROM comment WHERE issue_id IN (SELECT id FROM issue WHERE workspace_id=$1)`,
		`DELETE FROM activity_log WHERE workspace_id=$1`,
		`DELETE FROM mcp_call_log WHERE workspace_id=$1`,
	} {
		fx.Cleanup(t, query, fx.WorkspaceID)
	}
	token := mintScopedPATDirect(t, fx.UserID, []string{auth.PATScopeMCPRead, auth.PATScopeMCPWrite}, fx.WorkspaceID)
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	type receipt struct {
		ID            string `json:"id"`
		Identifier    string `json:"identifier"`
		IssueID       string `json:"issue_id"`
		Revision      int64  `json:"revision"`
		IssueRevision int64  `json:"issue_revision"`
		Description   string `json:"description"`
		Content       string `json:"content"`
	}
	type result struct {
		Issue           receipt  `json:"issue"`
		Comment         receipt  `json:"comment"`
		Truncated       bool     `json:"truncated"`
		TruncatedFields []string `json:"truncated_fields"`
		Continuation    string   `json:"continuation"`
	}
	requestID := 0
	call := func(t *testing.T, tool string, args map[string]any, wantTruncated bool) result {
		t.Helper()
		requestID++
		body, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": requestID, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": args},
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
			t.Fatalf("%s HTTP status = %d", tool, resp.StatusCode)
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
			t.Fatal(err)
		}
		if len(envelope.Error) != 0 || envelope.Result.IsError || len(envelope.Result.Content) != 1 {
			t.Fatalf("%s did not return a successful text result: %s", tool, raw)
		}
		text := envelope.Result.Content[0].Text
		if len(text) > 60000 || !utf8.ValidString(text) || !json.Valid([]byte(text)) {
			t.Fatalf("%s receipt must be valid UTF-8 JSON within 60,000 bytes; got %d bytes", tool, len(text))
		}
		var got result
		if err := json.Unmarshal([]byte(text), &got); err != nil {
			t.Fatal(err)
		}
		if got.Truncated != wantTruncated {
			t.Fatalf("%s truncated = %v, want %v", tool, got.Truncated, wantTruncated)
		}
		if wantTruncated && (len(got.TruncatedFields) == 0 || got.Continuation == "") {
			t.Fatalf("%s shortened result lacks truncation metadata", tool)
		}
		return got
	}
	assertAudit := func(t *testing.T, tool, target string) {
		t.Helper()
		var total, ok int
		fx.QueryRow(t, `SELECT count(*),count(*) FILTER (WHERE status='ok') FROM mcp_call_log WHERE workspace_id=$1 AND tool_name=$2 AND target_id=$3`, fx.WorkspaceID, tool, target).Scan(&total, &ok)
		if total != 1 || ok != 1 {
			t.Fatalf("%s audit rows = %d total, %d ok; want one successful call", tool, total, ok)
		}
	}

	for _, tc := range []struct {
		name      string
		content   string
		truncated bool
	}{
		{name: "CJK", content: strings.Repeat("界", 24576), truncated: true},
		{name: "emoji", content: strings.Repeat("🚀", 16384), truncated: true},
		{name: "escaped ASCII", content: strings.Repeat("\"\\", 20000), truncated: true},
		{name: "small control", content: "A short quoted note: \"ready\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			title := "Receipt fixture " + tc.name
			created := call(t, "create_issue", map[string]any{"title": title, "description": tc.content}, tc.truncated).Issue
			if _, err := uuid.Parse(created.ID); err != nil || created.Identifier == "" || created.Revision < 1 {
				t.Fatalf("create receipt lacks usable identity/revision: id=%q identifier=%q revision=%d", created.ID, created.Identifier, created.Revision)
			}
			var description string
			var revision int64
			var count int
			fx.QueryRow(t, `SELECT description,revision FROM issue WHERE id=$1`, created.ID).Scan(&description, &revision)
			fx.QueryRow(t, `SELECT count(*) FROM issue WHERE workspace_id=$1 AND title=$2`, fx.WorkspaceID, title).Scan(&count)
			if description != tc.content || revision != created.Revision || count != 1 {
				t.Fatal("create receipt does not match the single full stored issue")
			}
			assertAudit(t, "create_issue", created.ID)

			// Use the returned identifier and revision for the next real write.
			updatedContent := "Updated: " + tc.content
			updated := call(t, "update_issue", map[string]any{"issue": created.Identifier, "description": updatedContent, "expected_revision": created.Revision}, tc.truncated).Issue
			fx.QueryRow(t, `SELECT description,revision FROM issue WHERE id=$1`, created.ID).Scan(&description, &revision)
			if updated.ID != created.ID || description != updatedContent || revision != created.Revision+1 || updated.Revision != revision {
				t.Fatal("conditional update must store the full content and advance the returned revision once")
			}
			assertAudit(t, "update_issue", created.ID)

			comment := call(t, "add_comment", map[string]any{"issue": created.Identifier, "content": tc.content}, tc.truncated).Comment
			if _, err := uuid.Parse(comment.ID); err != nil || comment.IssueID != created.ID || comment.Revision < 1 {
				t.Fatal("comment receipt lacks usable identity or revision")
			}
			var storedContent string
			fx.QueryRow(t, `SELECT content,revision FROM comment WHERE id=$1`, comment.ID).Scan(&storedContent, &revision)
			fx.QueryRow(t, `SELECT count(*) FROM comment WHERE issue_id=$1`, created.ID).Scan(&count)
			if storedContent != tc.content || revision != comment.Revision || count != 1 {
				t.Fatal("comment receipt must identify one full stored comment")
			}
			fx.QueryRow(t, `SELECT revision FROM issue WHERE id=$1`, created.ID).Scan(&revision)
			if comment.IssueRevision != revision || revision != updated.Revision+1 {
				t.Fatal("comment receipt must preserve the issue's new revision")
			}
			assertAudit(t, "add_comment", comment.ID)
			if !tc.truncated && (created.Description != tc.content || updated.Description != updatedContent || comment.Content != tc.content) {
				t.Fatal("small results must retain their complete text")
			}
		})
	}
}
