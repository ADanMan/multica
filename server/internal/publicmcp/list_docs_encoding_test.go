package publicmcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
)

func TestListDocsPagesCountEncodedBytesAndPreserveScope(t *testing.T) {
	for name, title := range map[string]string{
		"CJK":     strings.Repeat("发布检查清单", 20),
		"emoji":   strings.Repeat("Release 🚀🧭 ", 12),
		"escaped": strings.Repeat("\"quoted\"\\path\tline\n\u2028\u2029", 8),
	} {
		for _, scope := range []string{"workspace", "private"} {
			t.Run(name+"/"+scope, func(t *testing.T) {
				const total = 480
				docs := make([]map[string]any, total)
				for i := range docs {
					docs[i] = map[string]any{
						"id":    fmt.Sprintf("00000000-0000-0000-0000-%012d", i),
						"title": fmt.Sprintf("%d %s", i, title), "visibility": scope,
					}
				}
				folders := []map[string]any{{"id": "folder-1", "title": title}}
				fallback := newFakeBackend(t, &[]recordedCall{})
				calls := 0
				svc := New(Config{AppURL: "https://multica.ai", Backend: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || r.URL.Path != "/api/docs" {
						fallback.ServeHTTP(w, r)
						return
					}
					calls++
					if got := r.URL.Query().Get("scope"); got != scope {
						t.Errorf("backend scope = %q, want %q", got, scope)
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"docs": docs, "folders": folders})
				})})
				pat := middleware.PATAuth{UserID: "user-1", Scopes: []string{auth.PATScopeMCPRead}}
				offset, pages, largest := 0, 0, 0
				for {
					pages++
					if pages > total {
						t.Fatal("pagination did not finish")
					}
					rec := postMCP(t, svc, "/w/acme/mcp", pat, map[string]any{
						"jsonrpc": "2.0", "id": pages, "method": "tools/call",
						"params": map[string]any{"name": toolListDocs, "arguments": map[string]any{"scope": scope, "offset": offset}},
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
					if len(text) > largest {
						largest = len(text)
					}
					if len(text) > maxToolResultBytes || !json.Valid([]byte(text)) {
						t.Fatalf("page %d: %d bytes, valid JSON = %t", pages, len(text), json.Valid([]byte(text)))
					}
					payload, isErr := decodeToolPayload(t, rec)
					if isErr || intVal(payload["total_docs"]) != total {
						t.Fatalf("page %d failed or lost total_docs", pages)
					}
					pageDocs, _ := payload["docs"].([]any)
					if len(pageDocs) == 0 || offset+len(pageDocs) > total {
						t.Fatalf("page %d does not advance through docs", pages)
					}
					pageFolders, _ := payload["folders"].([]any)
					if len(pageFolders) != 1 || pageFolders[0].(map[string]any)["title"] != title {
						t.Fatalf("page %d lost its folder title", pages)
					}
					for i, raw := range pageDocs {
						doc := raw.(map[string]any)
						want := docs[offset+i]
						if doc["id"] != want["id"] || doc["title"] != want["title"] || doc["url"] != svc.docURL("acme", stringVal(want["id"])) {
							t.Fatalf("page %d doc %d lost identity, title or URL", pages, i)
						}
					}
					offset += len(pageDocs)
					next, more := payload["next_offset"]
					if !more {
						break
					}
					if intVal(next) != offset {
						t.Fatalf("next_offset = %v, want %d", next, offset)
					}
				}
				t.Logf("listed %d docs in %d pages; largest encoded page %d bytes", offset, pages, largest)
				if offset != total || pages < 2 || calls != pages {
					t.Fatalf("listed %d/%d docs in %d pages with %d backend calls", offset, total, pages, calls)
				}
			})
		}
	}
}
