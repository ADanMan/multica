//go:build !windows

package agent

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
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

func TestMcodeWarmConfigurationAppliesOnceAndEvicts(t *testing.T) {
	for _, setting := range []string{"model", "thinking effort"} {
		t.Run(setting, func(t *testing.T) {
			bin, requests := writeFakeMcodeACPWithEffort(t)
			script, err := os.ReadFile(bin)
			if err != nil {
				t.Fatal(err)
			}
			fixture := strings.Replace(string(script), "#!/bin/sh\n", "#!/bin/sh\nprintf '%s\\n' \"$$\" >> \"$MCODE_REVIEW_SPAWNS\"\n", 1)
			fixture = strings.Replace(fixture, `"agentCapabilities":{}`, `"agentCapabilities":{"loadSession":true}`, 1)
			fixture = strings.Replace(fixture, `*'"method":"session/new"'*)`, `*'"method":"session/new"'*|*'"method":"session/load"'*)`, 1)
			writeTestExecutable(t, bin, []byte(fixture))
			dir := t.TempDir()
			spawns := filepath.Join(dir, "spawns")
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			pool := NewWarmSessionPool(WarmSessionPoolConfig{IdleTTL: time.Minute, MaxIdle: 2, Logger: logger})
			t.Cleanup(func() { pool.Close() })
			backend, err := New("mcode", Config{ExecutablePath: bin, Logger: logger, WarmPool: pool,
				Env: map[string]string{"MCODE_REVIEW_SPAWNS": spawns}})
			if err != nil {
				t.Fatal(err)
			}
			run := func(opts ExecOptions) Result {
				t.Helper()
				session, err := backend.Execute(t.Context(), "ship it", opts)
				if err != nil {
					t.Fatal(err)
				}
				for range session.Messages {
				}
				result := <-session.Result
				if result.Status != "completed" || pool.Len() != 1 {
					t.Fatalf("turn status=%s idle=%d error=%q", result.Status, pool.Len(), result.Error)
				}
				return result
			}
			opts := ExecOptions{Cwd: dir, Model: "m:minimax:MiniMax-M4:v:thinking", ThinkingLevel: "low"}
			first := run(opts)
			opts.ResumeSessionID = first.SessionID
			run(opts)
			data, err := os.ReadFile(requests)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(data), `"configId":"model"`) != 1 || strings.Count(string(data), `"configId":"thinkingEffort"`) != 1 {
				t.Fatalf("configuration must run once across two pooled turns:\n%s", data)
			}
			if setting == "model" {
				opts.Model = "m:minimax:MiniMax-M3:v:thinking"
			} else {
				opts.ThinkingLevel = "high"
			}
			run(opts)
			data, err = os.ReadFile(spawns)
			if err != nil {
				t.Fatal(err)
			}
			pids := strings.Fields(string(data))
			if len(pids) != 2 || pids[0] == pids[1] {
				t.Fatalf("changed configuration must use a fresh process: %q", data)
			}
			data, err = os.ReadFile(requests)
			if err != nil {
				t.Fatal(err)
			}
			raw := string(data)
			if strings.Count(raw, `"method":"session/load"`) != 1 || strings.Count(raw, `"configId":"model"`) != 2 || strings.Count(raw, `"configId":"thinkingEffort"`) != 2 || strings.Count(raw, `"method":"session/prompt"`) != 3 {
				t.Fatalf("replacement must load and configure before its prompt:\n%s", data)
			}
		})
	}
}
