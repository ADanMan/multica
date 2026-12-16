package publicmcp

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/fieldlimit"
	"github.com/multica-ai/multica/server/internal/middleware"
)

// Pinned comments are independent of both the issue description and the
// ordinary comment window, but share the same encoded response budget.
func TestGetIssueKeepsSmallIssueReadableWithLargePins(t *testing.T) {
	for _, tc := range []struct {
		name            string
		pinLength       int
		thread          bool
		includeComments bool
	}{
		{"large pins in thread summaries", 32000, false, true},
		{"large pins in expanded thread", 32000, true, true},
		{"small pins", 64, false, true},
		{"comments disabled", 32000, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content := strings.Repeat("p", tc.pinLength)
			if err := fieldlimit.CheckCommentContent(content, ""); err != nil {
				t.Fatalf("fixture exceeds the server's comment limit: %v", err)
			}
			pins := []map[string]any{
				{"id": "pin-1", "content": content},
				{"id": "pin-2", "content": content},
			}
			fallback := newFakeBackend(t, &[]recordedCall{})
			svc := New(Config{Backend: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/api/issues/ACM-42" {
					issue := map[string]any{
						"id": "iss-1", "identifier": "ACM-42", "title": "Small issue",
						"description": "A short description.", "status": "in_progress",
					}
					if r.URL.Query().Get("include") == "pinned_comments" {
						issue["pinned_comments"] = pins
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(issue)
					return
				}
				fallback.ServeHTTP(w, r)
			})})
			args := map[string]any{"issue": "ACM-42", "include_comments": tc.includeComments}
			if tc.thread {
				args["thread_id"] = "c-0"
			}
			rec := postMCP(t, svc, "/w/acme/mcp", middleware.PATAuth{
				UserID: "user-1", Scopes: []string{auth.PATScopeMCPRead},
			}, map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": "tools/call",
				"params": map[string]any{"name": toolGetIssue, "arguments": args},
			})
			var wire struct {
				Result struct {
					Content []struct{ Text string } `json:"content"`
				} `json:"result"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil || len(wire.Result.Content) != 1 {
				t.Fatalf("unexpected MCP response: %v", err)
			}
			text := wire.Result.Content[0].Text
			if !json.Valid([]byte(text)) || len(text) > maxToolResultBytes {
				t.Fatalf("small issue and valid-size pins produce unreadable tool JSON: bytes=%d valid=%t", len(text), json.Valid([]byte(text)))
			}
			payload, isErr := decodeToolPayload(t, rec)
			if isErr {
				t.Fatal("get_issue failed for a small issue")
			}
			issue, _ := payload["issue"].(map[string]any)
			if issue["identifier"] != "ACM-42" || issue["description"] != "A short description." {
				t.Fatal("small issue missing from the response")
			}
		})
	}
}
