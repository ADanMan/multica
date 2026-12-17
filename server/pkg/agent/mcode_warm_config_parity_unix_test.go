//go:build !windows

package agent

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

func runMcodeConfigParity(t *testing.T, warm bool, executable string, opts ExecOptions) Result {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := Config{ExecutablePath: executable, BuiltinRuntime: true, Logger: logger}
	if warm {
		pool := NewWarmSessionPool(WarmSessionPoolConfig{IdleTTL: time.Minute, MaxIdle: 2, Logger: logger})
		t.Cleanup(func() { pool.Close() })
		cfg.WarmPool = pool
	}
	backend, err := New("mcode", cfg)
	if err != nil {
		t.Fatal(err)
	}
	opts.Cwd = t.TempDir()
	session, err := backend.Execute(t.Context(), "ship it", opts)
	if err != nil {
		t.Fatal(err)
	}
	for range session.Messages {
	}
	return <-session.Result
}

func TestMcodeWarmConfigurationMatchesCold(t *testing.T) {
	const model = "m:minimax:MiniMax-M4:v:thinking"
	for _, transport := range []struct {
		name string
		warm bool
	}{{"cold", false}, {"warm", true}} {
		t.Run(transport.name, func(t *testing.T) {
			t.Run("model", func(t *testing.T) {
				bin, requests, _ := writeFakeMcodeACP(t, false)
				result := runMcodeConfigParity(t, transport.warm, bin, ExecOptions{Model: model})
				if result.Status != "completed" {
					t.Fatalf("model turn: %+v", result)
				}
				data, err := os.ReadFile(requests)
				if err != nil {
					t.Fatal(err)
				}
				raw := string(data)
				option := strings.Index(raw, `"configId":"model"`)
				prompt := strings.Index(raw, `"method":"session/prompt"`)
				if option < 0 || prompt < option || !strings.Contains(raw, `"value":"`+model+`"`) {
					t.Fatalf("selected model must be applied before prompting:\n%s", raw)
				}
			})
			t.Run("thinking effort", func(t *testing.T) {
				bin, requests := writeFakeMcodeACPWithEffort(t)
				result := runMcodeConfigParity(t, transport.warm, bin, ExecOptions{Model: model, ThinkingLevel: "low"})
				if result.Status != "completed" {
					t.Fatalf("thinking turn: %+v", result)
				}
				data, err := os.ReadFile(requests)
				if err != nil {
					t.Fatal(err)
				}
				raw := string(data)
				modelAt := strings.Index(raw, `"configId":"model"`)
				effortAt := strings.Index(raw, `"configId":"thinkingEffort"`)
				promptAt := strings.Index(raw, `"method":"session/prompt"`)
				if modelAt < 0 || effortAt < modelAt || promptAt < effortAt || !strings.Contains(raw, `"value":"low"`) {
					t.Fatalf("model and picked effort must precede the prompt:\n%s", raw)
				}
			})
			t.Run("rejected model", func(t *testing.T) {
				bin, requests := writeFakeMcodeACPRejectingModel(t)
				result := runMcodeConfigParity(t, transport.warm, bin, ExecOptions{Model: "m:minimax:MiniMax-M4:v:bogus"})
				data, err := os.ReadFile(requests)
				if err != nil {
					t.Fatal(err)
				}
				if result.Status != "failed" || result.SessionID != "" || strings.Contains(string(data), `"method":"session/prompt"`) {
					t.Fatalf("rejected selection must stop before prompting: status=%s session=%q\n%s", result.Status, result.SessionID, data)
				}
			})
			t.Run("confirmed usage model", func(t *testing.T) {
				const selected = "m:minimax:MiniMax-M3:v:thinking"
				bin := writeFakeMcodeACPWithUsage(t, model, selected)
				result := runMcodeConfigParity(t, transport.warm, bin, ExecOptions{Model: selected})
				usage, ok := result.Usage["MiniMax-M3"]
				if result.Status != "completed" || len(result.Usage) != 1 || !ok || usage.InputTokens != 100 || usage.OutputTokens != 30 {
					t.Fatalf("usage must follow the confirmed selected model: status=%s usage=%+v", result.Status, result.Usage)
				}
			})
		})
	}
}

func TestMcodeWarmFingerprintTracksConfiguration(t *testing.T) {
	b := &mcodeBackend{cfg: Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	base := ExecOptions{Cwd: t.TempDir(), Model: "m:minimax:MiniMax-M4:v:thinking", ThinkingLevel: "low"}
	fingerprint := b.mcodeWarmFingerprint("fixture-mcode", base, nil)
	for _, name := range []string{"model", "thinking effort"} {
		t.Run(name, func(t *testing.T) {
			changed := base
			if name == "model" {
				changed.Model = "m:minimax:MiniMax-M3:v:thinking"
			} else {
				changed.ThinkingLevel = "high"
			}
			if b.mcodeWarmFingerprint("fixture-mcode", changed, nil) == fingerprint {
				t.Fatal("changed session configuration must not reuse the previous process")
			}
		})
	}
}
