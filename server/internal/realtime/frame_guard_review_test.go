package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/fieldlimit"
	"github.com/redis/go-redis/v9"
)

// reviewPeerRedisHook replaces Redis transport, not the relay or hub. It sends
// the exact XADD envelope through the normal peer delivery function.
type reviewPeerRedisHook struct {
	peer   *Hub
	writes int
}

func (h *reviewPeerRedisHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h *reviewPeerRedisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h *reviewPeerRedisHook) ProcessHook(_ redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		if cmd.Name() != "xadd" {
			return fmt.Errorf("unexpected Redis command %s", cmd.Name())
		}
		fields := make(map[string]any)
		args := cmd.Args()
		for i := 1; i+1 < len(args); i++ {
			key, ok := args[i].(string)
			if !ok {
				continue
			}
			switch key {
			case "event_id", "event_type", "scope", "scope_id", "workspace_id", "actor_id", "created_at", "node_id", "payload_json":
				fields[key] = args[i+1]
			}
		}
		ev, ok := envelopeFromXMessage(redis.XMessage{Values: fields})
		if !ok {
			return errors.New("missing XADD payload")
		}
		h.writes++
		deliverEnvelope(h.peer, nil, nil, ev)
		cmd.(*redis.StringCmd).SetVal("1-0")
		return nil
	}
}

func TestReviewValidLargeWritesReachPeer(t *testing.T) {
	cases := []struct{ name, content, event string }{
		{"small comment control", "hello", "comment:created"},
		{"valid CJK comment", strings.Repeat("界", 24*1024), "comment:created"},
		{"valid escaped comment", strings.Repeat("<", 12*1024), "comment:created"},
		{"valid CJK description", strings.Repeat("界", 24*1024), "issue:updated"},
	}
	for _, relayKind := range []string{"legacy", "sharded"} {
		for _, tc := range cases {
			t.Run(relayKind+"/"+tc.name, func(t *testing.T) {
				if tc.event == "comment:created" {
					if err := fieldlimit.CheckCommentContent(tc.content, ""); err != nil {
						t.Fatal(err)
					}
				} else if err := fieldlimit.CheckIssueDescription(tc.content, ""); err != nil {
					t.Fatal(err)
				}
				entity := map[string]any{"id": "entity-1", "issue_id": "issue-1", "workspace_id": "workspace-1"}
				payload := map[string]any{}
				if tc.event == "comment:created" {
					entity["content"] = tc.content
					entity["author_type"] = "member"
					entity["author_id"] = "member-1"
					payload["comment"] = entity
				} else {
					entity["description"] = tc.content
					payload["issue"] = entity
				}
				frame, err := json.Marshal(map[string]any{"type": tc.event, "payload": payload, "actor_type": "member", "actor_id": "member-1"})
				if err != nil {
					t.Fatal(err)
				}
				local, peer := NewHub(), NewHub()
				localClient := attachRealtimeTestClient(local, ScopeWorkspace, "workspace-1")
				peerClient := attachRealtimeTestClient(peer, ScopeWorkspace, "workspace-1")
				hook := &reviewPeerRedisHook{peer: peer}
				rdb := redis.NewClient(&redis.Options{Addr: "unused", MaxRetries: -1, Dialer: func(context.Context, string, string) (net.Conn, error) {
					return nil, errors.New("unexpected real Redis connection")
				}})
				t.Cleanup(func() { _ = rdb.Close() })
				rdb.AddHook(hook)
				var publisher RelayPublisher
				if relayKind == "legacy" {
					publisher = NewRedisRelayWithClientsAndConfig(local, rdb, rdb, DefaultStreamRetentionConfig())
				} else {
					publisher = NewShardedStreamRelay(local, rdb, rdb, ShardedStreamRelayConfig{})
				}
				NewDualWriteBroadcaster(local, publisher).BroadcastToWorkspace("workspace-1", frame)
				select {
				case <-localClient.send:
				default:
					t.Fatal("local hub missed supported write")
				}
				select {
				case raw := <-peerClient.send:
					var got struct {
						Payload map[string]json.RawMessage `json:"payload"`
					}
					if err := json.Unmarshal(raw, &got); err != nil {
						t.Fatal(err)
					}
					if len(got.Payload) == 0 {
						t.Fatal("peer frame has no payload")
					}
				default:
					t.Fatalf("peer missed valid %s (%d bytes); local delivery succeeded, Redis writes=%d", tc.event, len(frame), hook.writes)
				}
			})
		}
	}
}
