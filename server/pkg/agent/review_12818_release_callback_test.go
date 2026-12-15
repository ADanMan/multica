package agent

import (
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"
)

// Model an AfterFunc callback already dispatched before Stop, but delayed
// before it can enter releaseHeldResult (for example on the turn mutex).
// Explicit gates control the ordering without sleeps or a real CLI.
func TestReview12818QueuedReleaseCallback(t *testing.T) {
	for _, tc := range []struct {
		name, nextEvent, reason string
		wantEnd                 bool
	}{
		{name: "no notification turn", reason: "background tasks ended and no new turn started", wantEnd: true},
		{name: "notification init cancels release", nextEvent: `{"type":"system","subtype":"init","session_id":"notification"}`, reason: "background tasks ended and no new turn started"},
		{name: "new background task cancels release", nextEvent: `{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"new-task"}]}`, reason: "background tasks ended and no new turn started"},
		{name: "hard hold limit still applies after init", nextEvent: `{"type":"system","subtype":"init","session_id":"notification"}`, reason: "background tasks outlived the hold limit", wantEnd: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn := &claudeTurn{
				backend:  &claudeBackend{cfg: Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}},
				proc:     &claudeProcess{pooled: true},
				resultCh: make(chan struct{}),
				msgCh:    make(chan Message, 4),
			}
			t.Cleanup(turn.endHold)
			dispatched := make(chan struct{})
			continueExpiry := make(chan struct{})
			done := make(chan struct{})
			turn.mu.Lock()
			turn.startHoldLocked()
			turn.startReleaseTimerLocked()
			gen := turn.holdGen
			// Use the same AfterFunc callback as production with a test-only
			// gate before entry. Stop must now encounter a dispatched callback.
			var expired *time.Timer
			callback := func() {
				close(dispatched)
				<-continueExpiry
				turn.releaseHeldResult(gen, tc.reason)
				close(done)
			}
			if tc.reason == "background tasks outlived the hold limit" {
				turn.holdTimer.Stop()
				turn.holdTimer = time.AfterFunc(0, callback)
				expired = turn.holdTimer
			} else {
				turn.releaseTimer.Stop()
				turn.releaseTimer = time.AfterFunc(0, callback)
				expired = turn.releaseTimer
			}
			turn.mu.Unlock()
			<-dispatched
			if expired.Stop() {
				close(continueExpiry)
				<-done
				t.Fatal("precondition: callback was not dispatched")
			}
			if tc.nextEvent != "" {
				var event claudeSDKMessage
				if err := json.Unmarshal([]byte(tc.nextEvent), &event); err != nil {
					close(continueExpiry)
					<-done
					t.Fatal(err)
				}
				turn.handleMessage(event)
			}
			close(continueExpiry)
			<-done

			ended := false
			select {
			case <-turn.resultCh:
				ended = true
			default:
			}
			if ended != tc.wantEnd {
				t.Fatalf("queued expiry ended turn = %v, want %v", ended, tc.wantEnd)
			}
		})
	}
}
