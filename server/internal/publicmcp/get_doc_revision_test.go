package publicmcp

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
)

// A cursor is a byte position, not a snapshot. Every page must expose the
// current revision so a client can discard mixed revisions and restart.
func TestGetDocPaginationObservesBackendChanges(t *testing.T) {
	for _, change := range []string{"revision", "deleted"} {
		t.Run(change, func(t *testing.T) {
			content := strings.Repeat("旧稿 🚀 \"quoted\" \\path\n", 7000)
			revision, title, deleted, reads := 7, "Original draft", false, 0
			fallback := newFakeBackend(t, &[]recordedCall{})
			svc := New(Config{Backend: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/docs/"+testDocID {
					fallback.ServeHTTP(w, r)
					return
				}
				reads++
				if deleted {
					http.Error(w, `{"error":"doc not found"}`, http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"id": testDocID, "title": title, "content": content, "revision": revision})
			})})
			pat := middleware.PATAuth{UserID: "user-1", Scopes: []string{auth.PATScopeMCPRead}}
			calls := 0
			call := func(offset int, wantError bool) map[string]any {
				t.Helper()
				calls++
				rec := postMCP(t, svc, "/w/acme/mcp", pat, map[string]any{
					"jsonrpc": "2.0", "id": calls, "method": "tools/call",
					"params": map[string]any{"name": toolGetDoc, "arguments": map[string]any{"doc_id": testDocID, "offset": offset}},
				})
				payload, isError := decodeToolPayload(t, rec)
				if isError != wantError {
					t.Fatalf("call %d error=%v, want %v", calls, isError, wantError)
				}
				var wire struct {
					Result struct {
						Content []struct {
							Text string `json:"text"`
						} `json:"content"`
					} `json:"result"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil {
					t.Fatal(err)
				}
				if len(wire.Result.Content) != 1 {
					t.Fatal("want one text result")
				}
				text := wire.Result.Content[0].Text
				if len(text) > maxToolResultBytes || !utf8.ValidString(text) || (!wantError && !json.Valid([]byte(text))) {
					t.Fatal("page is not bounded UTF-8 JSON")
				}
				if wantError && !strings.Contains(text, "404") {
					t.Fatal("deleted document must report the backend not-found error")
				}
				if !wantError {
					doc, ok := payload["doc"].(map[string]any)
					if !ok || doc["id"] != testDocID || doc["title"] != title || intVal(doc["revision"]) != revision {
						t.Fatal("page lacks current identity, title or revision")
					}
					if payload["workspace"] != "acme" {
						t.Fatal("page lost its workspace")
					}
				}
				return payload
			}
			first := call(0, false)
			offset := intVal(first["next_offset"])
			if offset <= 0 || offset >= len(content) {
				t.Fatal("fixture must have a continuation")
			}
			if change == "deleted" {
				deleted = true
				call(offset, true)
			} else {
				content = "New introduction 🧭\n" + strings.Repeat("新版 界 😀\t\"ready\"\\\n", 8000)
				revision, title = 8, "Revised draft"
				call(offset, false) // Old cursor must expose the new revision, not a stale snapshot.
				var joined strings.Builder
				offset = 0
				for page := 0; ; page++ {
					if page > 20 {
						t.Fatal("pagination did not finish")
					}
					payload := call(offset, false)
					doc := payload["doc"].(map[string]any)
					part := stringVal(doc["content"])
					joined.WriteString(part)
					next, more := payload["next_offset"]
					if !more {
						break
					}
					end := intVal(next)
					if part == "" || end <= offset || end > len(content) || !utf8.ValidString(content[:end]) {
						t.Fatal("cursor does not advance on a UTF-8 boundary")
					}
					offset = end
				}
				if joined.String() != content {
					t.Fatal("restart did not reconstruct the revised document exactly")
				}
				// At EOF, metadata remains usable and pagination terminates.
				eof := call(len(content), false)
				if _, more := eof["next_offset"]; more {
					t.Fatal("EOF must not return a continuation")
				}
				if stringVal(eof["doc"].(map[string]any)["content"]) != "" {
					t.Fatal("EOF must have empty content")
				}
			}
			if reads != calls {
				t.Fatalf("backend reads=%d, want one per call (%d)", reads, calls)
			}
		})
	}
}

// Resource rendering must fetch the original content, not reuse a tool page.
// The separate resources/read wire-size policy is outside this assertion.
func TestGetDocPagingPreservesFullResourceRendering(t *testing.T) {
	content := strings.Repeat("章节 🚀 \"quoted\"\n", 8000)
	svc := newDocService(t, content)
	cc := &callContext{pat: middleware.PATAuth{UserID: "user-1", Scopes: []string{auth.PATScopeMCPRead}}}
	markdown, err := svc.readDocResourceMarkdown(t.Context(), cc, workspaceSummary{ID: "ws-1", Slug: "acme"}, testDocID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(markdown, strings.TrimSpace(content)+"\n") {
		t.Fatal("resource renderer lost the full document content")
	}
}
