//go:build unix

package agent

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCodexWarmTerminalStatusEvictionAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, status, priorError string
		failed                   bool
	}{
		{name: "missing", failed: true},
		{name: "nonterminal", status: `,"status":"inProgress"`, failed: true},
		{name: "unknown", status: `,"status":"unexpected"`, failed: true},
		{name: "completed", status: `,"status":"completed"`},
		{name: "earlier error", priorError: "original fixture failure", failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			spawnLog := filepath.Join(dir, "spawns.log")
			codexHome := filepath.Join(dir, "codex-home")
			if err := os.MkdirAll(codexHome, 0o700); err != nil {
				t.Fatal(err)
			}
			fakeCodex := filepath.Join(dir, "codex")
			script := `#!/bin/sh
printf '%s\n' "$$" >> "$SPAWN_LOG"
turn=0
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id"
      ;;
    *'"method":"thread/start"'*|*'"method":"thread/resume"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"thread":{"id":"thr-terminal"}}}\n' "$id"
      ;;
    *'"method":"turn/start"'*)
      turn=$((turn + 1))
      printf '{"jsonrpc":"2.0","id":%s,"result":{"turn":{"id":"turn-%s"}}}\n' "$id" "$turn"
      printf '{"jsonrpc":"2.0","method":"turn/started","params":{"threadId":"thr-terminal","turn":{"id":"turn-%s"}}}\n' "$turn"
      printf '{"jsonrpc":"2.0","method":"item/completed","params":{"threadId":"thr-terminal","turnId":"turn-%s","item":{"type":"agentMessage","id":"msg-%s","phase":"final_answer","text":"fixture reply"}}}\n' "$turn" "$turn"
      case "$line" in
        *'second turn'*)
          if [ -n '` + tc.priorError + `' ]; then
            printf '{"jsonrpc":"2.0","method":"error","params":{"threadId":"thr-terminal","turnId":"turn-%s","error":{"message":"` + tc.priorError + `"}}}\n' "$turn"
          fi
          printf '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr-terminal","turn":{"id":"turn-%s"` + tc.status + `}}}\n' "$turn"
          ;;
        *)
          printf '{"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":"thr-terminal","turn":{"id":"turn-%s","status":"completed"}}}\n' "$turn"
          ;;
      esac
      ;;
  esac
done
`
			writeTestExecutable(t, fakeCodex, []byte(script))
			pool := NewWarmSessionPool(WarmSessionPoolConfig{
				IdleTTL: time.Minute, MaxIdle: 2,
				Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			})
			defer pool.Close()
			assertSpawns := func(want int) {
				t.Helper()
				data, err := os.ReadFile(spawnLog)
				if err != nil {
					t.Fatal(err)
				}
				if got := len(splitNonEmptyLines(string(data))); got != want {
					t.Fatalf("spawned %d processes, want %d", got, want)
				}
			}
			for i, prompt := range []string{"first turn", "second turn", "healthy third turn"} {
				b, err := New("codex", Config{
					ExecutablePath: fakeCodex, TaskID: fmt.Sprintf("task-%d", i), WarmPool: pool,
					Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
					Env:    map[string]string{"CODEX_HOME": codexHome, "SPAWN_LOG": spawnLog, "MULTICA_AGENT_ID": "terminal-fixture"},
				})
				if err != nil {
					t.Fatal(err)
				}
				opts := ExecOptions{Cwd: dir, Model: "fixture-model", Timeout: 15 * time.Second}
				if i > 0 {
					opts.ResumeSessionID = "thr-terminal"
				}
				sess, err := b.Execute(t.Context(), prompt, opts)
				if err != nil {
					t.Fatal(err)
				}
				got := collectParityOutcome(t, sess).result
				if i == 1 && tc.failed {
					wantError := tc.priorError
					if wantError == "" {
						wantError = "codex turn/completed missing a valid terminal status"
					}
					if got.Status != "failed" || got.Error != wantError || pool.Len() != 0 {
						t.Fatalf("failed warm turn: status=%q error=%q idle=%d", got.Status, got.Error, pool.Len())
					}
				} else if got.Status != "completed" || got.Error != "" || got.Output != "fixture reply" || pool.Len() != 1 {
					t.Fatalf("turn %d: result=%+v idle=%d", i+1, got, pool.Len())
				}
				if got.SessionID != "thr-terminal" || got.ResumeRejected {
					t.Fatalf("turn %d lost session continuity: %+v", i+1, got)
				}
				wantSpawns := 1
				if i == 2 && tc.failed {
					wantSpawns = 2
				}
				assertSpawns(wantSpawns)
			}
		})
	}
}
