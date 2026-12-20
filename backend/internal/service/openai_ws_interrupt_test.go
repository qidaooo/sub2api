package service

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIWSInterruptEnvelope(t *testing.T) {
	const valid = `{"type":"response.interrupt","response_id":"resp_1","mode":"discard_partial_items"}`
	require.Equal(t, "resp_1", openAIWSInterruptID([]byte(valid)))
	for _, raw := range []string{
		strings.Replace(valid, "response.interrupt", "response.create", 1),
		strings.Replace(valid, "discard_partial_items", "invalid", 1),
		strings.Replace(valid, `"resp_1"`, `123`, 1),
		strings.Replace(valid, "resp_1", "", 1),
		strings.Replace(valid, "resp_1", strings.Repeat("x", 1025), 1),
		valid[:len(valid)-1],
		valid[:len(valid)-1] + `,"response_id":"resp_2"}`,
		valid[:len(valid)-1] + `,"input":[]}`,
	} {
		require.Empty(t, openAIWSInterruptID([]byte(raw)))
	}
}

type interruptOAuthUpstream struct {
	openAIWSCaptureConn
	frames chan []byte
}

func (c *interruptOAuthUpstream) ReadMessage(ctx context.Context) ([]byte, error) {
	select {
	case raw, ok := <-c.frames:
		if !ok {
			return nil, io.EOF
		}
		return raw, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestOpenAIWSInterruptOAuth(t *testing.T) {
	for _, scenario := range []string{"interrupt", "queued_create", "upstream_closed"} {
		t.Run(scenario, func(t *testing.T) {
			cfg := newWSFailLoudTestConfig()
			cfg.Gateway.OpenAIWS.ForwardResponseInterrupt = true
			upstream := &interruptOAuthUpstream{frames: make(chan []byte, 4)}
			pool := newOpenAIWSConnPool(cfg)
			t.Cleanup(pool.Close)
			pool.setClientDialerForTest(&openAIWSQueueDialer{conns: []openAIWSClientConn{upstream}})
			svc := &OpenAIGatewayService{cfg: cfg, cache: &stubGatewayCache{}, openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(), openaiWSPool: pool}
			account := &Account{ID: 902, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1,
				Extra: map[string]any{"openai_oauth_responses_websockets_v2_enabled": true}}
			server, done := startWSIngressTestServer(t, svc, account)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			client, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			require.NoError(t, err)
			defer func() { _ = client.CloseNow() }()
			read := func(kind string) {
				t.Helper()
				_, frame, err := client.Read(ctx)
				require.NoError(t, err)
				require.Equal(t, kind, gjson.GetBytes(frame, "type").String())
			}
			waitWrite := func(index int, kind string) {
				t.Helper()
				require.Eventually(t, func() bool {
					upstream.mu.Lock()
					defer upstream.mu.Unlock()
					return len(upstream.writes) > index && upstream.writes[index]["type"] == kind
				}, time.Second, time.Millisecond)
			}
			create := []byte(`{"type":"response.create","model":"gpt-6-luna","input":"Hello"}`)
			require.NoError(t, client.Write(ctx, coderws.MessageText, create))
			waitWrite(0, "response.create")
			upstream.frames <- []byte(`{"type":"response.created","response":{"id":"resp_1"}}`)
			read("response.created")
			if scenario == "upstream_closed" {
				close(upstream.frames)
				select {
				case err := <-done:
					require.Error(t, err)
				case <-ctx.Done():
					t.Fatal("downstream reader outlived a failed upstream")
				}
				return
			}
			if scenario == "interrupt" {
				cmd := json.RawMessage(`{"type":"response.interrupt","response_id":"resp_1","mode":"discard_partial_items"}`)
				require.NoError(t, client.Write(ctx, coderws.MessageText, cmd))
				waitWrite(1, "response.interrupt")
				upstream.frames <- []byte(`{"type":"response.interrupt.accepted","response_id":"resp_1"}`)
				read("response.interrupt.accepted")
				upstream.frames <- []byte(`{"type":"response.incomplete","response":{"id":"resp_1","output":[],"incomplete_details":{"reason":"interrupted"}}}`)
				read("response.incomplete")
				require.NoError(t, client.Write(ctx, coderws.MessageText, create))
				waitWrite(2, "response.create")
			} else {
				require.NoError(t, client.Write(ctx, coderws.MessageText, create))
				upstream.frames <- []byte(`{"type":"response.completed","response":{"id":"resp_1","output":[]}}`)
				read("response.completed")
				waitWrite(1, "response.create")
			}
			upstream.frames <- []byte(`{"type":"response.completed","response":{"id":"resp_2","output":[]}}`)
			read("response.completed")
			require.NoError(t, client.Close(coderws.StatusNormalClosure, ""))
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-ctx.Done():
				t.Fatal("session did not exit")
			}
		})
	}
}
