//go:build unix

package agent

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

// Both feature branches must preserve the mode contract when pooling is on.
func TestOpenCodeModeSelectionWithWarmPool(t *testing.T) {
	for _, pooled := range []bool{false, true} {
		for _, tc := range []struct {
			name, mode, fixture string
			wantFailure         bool
		}{
			{name: "unset"},
			{name: "plan", mode: "plan"},
			{name: "unavailable", mode: "missing", wantFailure: true},
			{name: "refused", mode: "plan", fixture: "mode-refused", wantFailure: true},
		} {
			name := "cold/"
			if pooled {
				name = "pooled/"
			}
			t.Run(name+tc.name, func(t *testing.T) {
				backend, logPath := newFakeOpencodeACP(t, "opencode v2.2.0", tc.fixture)
				if pooled {
					pool := NewWarmSessionPool(WarmSessionPoolConfig{IdleTTL: time.Minute, MaxIdle: 2, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
					t.Cleanup(func() { pool.Close() })
					backend.(*opencodeBackend).cfg.WarmPool = pool
				}
				session, err := backend.Execute(t.Context(), "mode integration", ExecOptions{
					Cwd: t.TempDir(), OpenCodeMode: tc.mode, Model: "opencode/picked",
				})
				if err != nil {
					t.Fatal(err)
				}
				for range session.Messages {
				}
				result := <-session.Result
				data, err := os.ReadFile(logPath)
				if err != nil {
					t.Fatal(err)
				}
				var selected []string
				prompted, selectionAfterPrompt := false, false
				for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
					var request struct {
						Method string `json:"method"`
						Params struct {
							ConfigID string `json:"configId"`
							Value    string `json:"value"`
						} `json:"params"`
					}
					if err := json.Unmarshal([]byte(line), &request); err != nil {
						t.Fatal(err)
					}
					if request.Method == "session/set_config_option" && request.Params.ConfigID == "mode" {
						selected = append(selected, request.Params.Value)
						selectionAfterPrompt = selectionAfterPrompt || prompted
					}
					prompted = prompted || request.Method == "session/prompt"
				}
				if tc.wantFailure {
					if result.Status != "failed" || !strings.Contains(result.Error, "mode") || prompted {
						t.Fatalf("rejected mode: status=%s selected=%v prompted=%t", result.Status, selected, prompted)
					}
					return
				}
				if result.Status != "completed" || !prompted || selectionAfterPrompt {
					t.Fatalf("mode turn: status=%s selected=%v prompted=%t late=%t", result.Status, selected, prompted, selectionAfterPrompt)
				}
				if tc.mode == "" {
					if len(selected) != 0 {
						t.Fatalf("unset mode sent a selection: %v", selected)
					}
				} else if len(selected) != 1 || selected[0] != tc.mode {
					t.Fatalf("configured mode %q was not selected before the prompt: %v", tc.mode, selected)
				}
			})
		}
	}
}

func TestOpenCodeWarmFingerprintSeparatesModes(t *testing.T) {
	backend := &opencodeBackend{cfg: Config{BuiltinRuntime: true, CLIVersion: "2.2.0"}}
	opts := ExecOptions{Cwd: t.TempDir(), OpenCodeMode: "plan"}
	plan := backend.opencodeWarmFingerprint("fixture-opencode", opts, nil)
	opts.ResumeSessionID = "same-conversation"
	if got := backend.opencodeWarmFingerprint("fixture-opencode", opts, nil); got != plan {
		t.Fatal("resume pointer changed the fingerprint for the same mode")
	}
	opts.OpenCodeMode = "build"
	if got := backend.opencodeWarmFingerprint("fixture-opencode", opts, nil); got == plan {
		t.Fatal("different configured modes reuse the same warm fingerprint")
	}
}
