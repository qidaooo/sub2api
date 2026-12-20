package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	interruptCreate       = `{"type":"response.create","model":"gpt-5.1","input":[{"role":"user","content":"first"}]}`
	interruptCreated      = `{"type":"response.created","response":{"id":"resp_live","model":"gpt-5.1"}}`
	interruptCommand      = `{"type":"response.interrupt","response_id":"resp_live","mode":"discard_partial_items"}`
	interruptAccepted     = `{"type":"response.interrupt.accepted","response_id":"resp_live","sequence_number":3}`
	interruptRejected     = `{"type":"response.interrupt.failed","response_id":"resp_live","sequence_number":3}`
	interruptNotConfirmed = `{"type":"response.interrupt.failed","response_id":"resp_live"}`
	interruptMetadata     = `{"type":"codex.rate_limits","rate_limits":{}}`
	interruptIncomplete   = `{"type":"response.incomplete","response":{"id":"resp_live","status":"incomplete","incomplete_details":{"reason":"interrupted"},"output":[],"usage":{"input_tokens":10,"output_tokens":2}}}`
	interruptCompleted    = `{"type":"response.completed","response":{"id":"resp_live","output":[],"usage":{"input_tokens":10,"output_tokens":3}}}`
	interruptNext         = `{"type":"response.create","model":"gpt-5.1","input":[{"role":"user","content":"second"}]}`
	nextCompleted         = `{"type":"response.completed","response":{"id":"resp_next","output":[],"usage":{"input_tokens":2,"output_tokens":1}}}`
)

// The fake upstream never completes a live turn until it sees the interrupt.
// Only the gateway may acquire slots. No database, Redis, or external API is used.
func TestOpenAIResponsesWebSocket_Interrupt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replies []string
	}{
		{"accepted", []string{interruptAccepted, interruptIncomplete}},
		{"rejected", []string{interruptRejected, interruptCompleted}},
		{"terminal_before_ack", []string{interruptCompleted, interruptAccepted}},
		{"metadata_then_ack", []string{interruptCompleted, interruptMetadata, interruptAccepted}},
		{"ignore_unrelated_acks", []string{interruptAccepted, interruptIncomplete}},
		{"missing_ack", []string{interruptCompleted}},
		{"stale_then_valid", []string{interruptAccepted, interruptIncomplete}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frames := make(chan string, 8)
			var connections, admissions atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := coderws.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer func() { _ = ws.CloseNow() }()
				connection := connections.Add(1)
				ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
				defer cancel()
				batches := [][]string{{interruptCreated}, tc.replies, {nextCompleted}}
				if tc.name == "ignore_unrelated_acks" {
					stale := strings.Replace(interruptAccepted, "resp_live", "resp_old", 1)
					batches[0] = []string{stale, interruptCreated}
					batches[1] = []string{stale, interruptAccepted, interruptAccepted, interruptIncomplete}
					batches[2] = []string{interruptAccepted, nextCompleted}
				}
				if tc.name == "missing_ack" && connection == 2 {
					batches = batches[2:]
				}
				for _, replies := range batches {
					_, raw, err := ws.Read(ctx)
					if err != nil {
						return
					}
					frames <- string(raw)
					for _, reply := range replies {
						if ws.Write(ctx, coderws.MessageText, []byte(reply)) != nil {
							return
						}
					}
				}
				_, _, _ = ws.Read(ctx)
			}))
			t.Cleanup(upstream.Close)
			url, slots := newOpenAIWSLocalGateway(t, upstream.URL, func(int32) bool { admissions.Add(1); return true }, true, "ctx_pool")
			client := dialOpenAIWSUserSlotTestClient(t, url)
			read := func(want string) {
				t.Helper()
				event, err := readOpenAIWSUserSlotTestEvent(client)
				require.NoError(t, err)
				require.JSONEq(t, want, string(event))
			}
			writeOpenAIWSUserSlotTestMessage(t, client, interruptCreate)
			read(interruptCreated)
			if tc.name == "stale_then_valid" {
				writeOpenAIWSUserSlotTestMessage(t, client, strings.Replace(interruptCommand, "resp_live", "resp_old", 1))
			}
			writeOpenAIWSUserSlotTestMessage(t, client, interruptCommand)
			for _, reply := range tc.replies {
				read(reply)
			}
			if tc.name == "missing_ack" {
				read(interruptNotConfirmed)
			}
			require.Eventually(t, func() bool {
				return atomic.LoadInt32(&slots.releaseUserCalled) == 1 && atomic.LoadInt32(&slots.releaseAccountCalled) == 1
			}, 3*time.Second, time.Millisecond)
			require.EqualValues(t, 1, admissions.Load())
			if tc.name == "stale_then_valid" {
				writeOpenAIWSUserSlotTestMessage(t, client, interruptCommand)
			}
			writeOpenAIWSUserSlotTestMessage(t, client, interruptNext)
			read(nextCompleted)
			require.Eventually(t, func() bool {
				return atomic.LoadInt32(&slots.releaseUserCalled) == 2 && atomic.LoadInt32(&slots.releaseAccountCalled) == 2
			}, time.Second, time.Millisecond)
			require.EqualValues(t, 2, admissions.Load())
			if tc.name == "missing_ack" {
				require.EqualValues(t, 2, connections.Load())
			} else {
				require.EqualValues(t, 1, connections.Load())
			}
			require.Len(t, frames, 3)
			require.Equal(t, "response.create", gjson.Get(<-frames, "type").String())
			require.JSONEq(t, interruptCommand, <-frames)
			require.Equal(t, "response.create", gjson.Get(<-frames, "type").String())
		})
	}
}

func TestOpenAIResponsesWebSocket_LateInterrupt(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		enabled bool
	}{
		{"ctx_pool", false}, {"ctx_pool", true}, {"shared", true}, {"dedicated", true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			var messages atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := coderws.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer func() { _ = ws.CloseNow() }()
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				defer cancel()
				for _, reply := range []string{interruptCompleted, nextCompleted} {
					_, raw, err := ws.Read(ctx)
					if err != nil {
						return
					}
					if gjson.GetBytes(raw, "type").String() != "response.create" {
						t.Error("unexpected control frame reached upstream")
						return
					}
					messages.Add(1)
					if ws.Write(ctx, coderws.MessageText, []byte(reply)) != nil {
						return
					}
				}
				_, _, _ = ws.Read(ctx)
			}))
			t.Cleanup(upstream.Close)
			url, _ := newOpenAIWSLocalGateway(t, upstream.URL, func(int32) bool { return true }, tc.enabled, tc.mode)
			client := dialOpenAIWSUserSlotTestClient(t, url)
			writeOpenAIWSUserSlotTestMessage(t, client, interruptCreate)
			first, err := readOpenAIWSUserSlotTestEvent(client)
			require.NoError(t, err)
			require.JSONEq(t, interruptCompleted, string(first))
			writeOpenAIWSUserSlotTestMessage(t, client, interruptCommand)
			if !tc.enabled || tc.mode != "ctx_pool" {
				_, err = readOpenAIWSUserSlotTestEvent(client)
				require.Equal(t, coderws.StatusPolicyViolation, coderws.CloseStatus(err))
				require.ErrorContains(t, err, "unsupported websocket request type: response.interrupt")
				require.EqualValues(t, 1, messages.Load())
				return
			}
			rejection, err := readOpenAIWSUserSlotTestEvent(client)
			require.NoError(t, err)
			require.JSONEq(t, interruptNotConfirmed, string(rejection))
			writeOpenAIWSUserSlotTestMessage(t, client, interruptNext)
			event, err := readOpenAIWSUserSlotTestEvent(client)
			require.NoError(t, err)
			require.JSONEq(t, nextCompleted, string(event))
			require.EqualValues(t, 2, messages.Load())
		})
	}
}
