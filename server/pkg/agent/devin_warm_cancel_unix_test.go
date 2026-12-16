//go:build !windows

package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDevinWarmCancelledFollowupIsNotReused(t *testing.T) {
	for _, mode := range []string{"acknowledge", "ignore", "complete"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			events := filepath.Join(dir, "events")
			fake := filepath.Join(dir, "fixture-devin")
			writeTestExecutable(t, fake, []byte(`#!/bin/sh
if [ "$1" != acp ]; then
  printf '{"messages":[]}\n'
  exit 0
fi
printf '%s spawn\n' "$$" >> "$REVIEW_EVENTS"
pending=
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}}\n' "$id" ;;
    *'"method":"session/new"'*|*'"method":"session/load"'*)
      case "$line" in
        *'"method":"session/load"'*) printf '%s load\n' "$$" >> "$REVIEW_EVENTS" ;;
      esac
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"ses-cancel-review"}}\n' "$id" ;;
    *'"method":"session/prompt"'*)
      printf '%s prompt\n' "$$" >> "$REVIEW_EVENTS"
      case "$line" in
        *'"text":"wait"'*) pending=$id; text=waiting ;;
        *'"text":"first"'*) text=first ;;
        *) text=third ;;
      esac
      printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses-cancel-review","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"%s"}}}}\n' "$text"
      if [ "$text" != waiting ]; then
        printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id"
      fi ;;
    *'"method":"session/cancel"'*)
      printf '%s cancel\n' "$$" >> "$REVIEW_EVENTS"
      case "$REVIEW_CANCEL_MODE" in
        acknowledge) reason=cancelled ;;
        complete) reason=end_turn ;;
        *) continue ;;
      esac
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"%s"}}\n' "$pending" "$reason" ;;
  esac
done
`))
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			pool := NewWarmSessionPool(WarmSessionPoolConfig{IdleTTL: time.Minute, MaxIdle: 2, Logger: logger})
			t.Cleanup(func() { pool.Close() })
			backend, err := New("devin", Config{
				ExecutablePath: fake, BuiltinRuntime: true, TaskID: "cancel-review", Logger: logger, WarmPool: pool,
				Env: map[string]string{"REVIEW_EVENTS": events, "REVIEW_CANCEL_MODE": mode},
			})
			if err != nil {
				t.Fatal(err)
			}
			run := func(ctx context.Context, prompt, resume string) *Session {
				t.Helper()
				session, err := backend.Execute(ctx, prompt, ExecOptions{Cwd: dir, ResumeSessionID: resume})
				if err != nil {
					t.Fatal(err)
				}
				return session
			}
			finish := func(session *Session) Result {
				t.Helper()
				for range session.Messages {
				}
				return <-session.Result
			}
			readEvents := func() []string {
				t.Helper()
				data, err := os.ReadFile(events)
				if err != nil {
					t.Fatal(err)
				}
				return strings.Split(strings.TrimSpace(string(data)), "\n")
			}
			first := finish(run(t.Context(), "first", ""))
			if first.Status != "completed" || first.Output != "first" || pool.Len() != 1 {
				t.Fatalf("first turn did not park: status=%s idle=%d", first.Status, pool.Len())
			}
			pid, err := strconv.Atoi(strings.Fields(readEvents()[0])[0])
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			second := run(ctx, "wait", first.SessionID)
			waiting := false
			for message := range second.Messages {
				if message.Type == MessageText && message.Content == "waiting" {
					waiting = true
					cancel()
				}
			}
			cancelled := <-second.Result
			if !waiting || cancelled.Status != "aborted" || pool.Len() != 0 {
				t.Fatalf("cancelled follow-up: waiting=%t status=%s idle=%d", waiting, cancelled.Status, pool.Len())
			}
			waitProcessGone(t, pid)
			before := strings.Join(readEvents(), "\n")
			if strings.Count(before, " spawn") != 1 || !strings.Contains(before, strconv.Itoa(pid)+" cancel") {
				t.Fatalf("follow-up did not reuse and cancel the original process: %s", before)
			}
			third := finish(run(t.Context(), "third", first.SessionID))
			if third.Status != "completed" || third.Output != "third" || pool.Len() != 1 {
				t.Fatalf("cold continuation failed: status=%s output=%q idle=%d", third.Status, third.Output, pool.Len())
			}
			after := strings.Join(readEvents(), "\n")
			if strings.Count(after, " spawn") != 2 || strings.Count(after, " load") != 1 || strings.Count(after, " prompt") != 3 {
				t.Fatalf("continuation did not spawn and load a fresh process: %s", after)
			}
		})
	}
}
