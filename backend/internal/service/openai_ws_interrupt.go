package service

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	coderws "github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

// Codex sends one interrupt per active response, after receiving its ID.
// Only accept this control envelope. Other frames go through normal admission.
func openAIWSInterruptID(raw []byte) string {
	if len(raw) > 1024 || !gjson.ValidBytes(raw) {
		return ""
	}
	if _, conflict := requestmodel.ConflictingField("application/json", raw); conflict {
		return ""
	}
	fields := gjson.ParseBytes(raw).Map()
	if len(fields) != 3 || fields["type"].Str != "response.interrupt" || fields["mode"].Str != "discard_partial_items" {
		return ""
	}
	return fields["response_id"].Str
}

// Only this reader touches the downstream socket until the inter-turn loop
// consumes its result. An early create is buffered, never sent to the upstream.
type openAIWSInterruptRead struct {
	done       chan openAIWSClientReadResult
	cancel     context.CancelFunc
	responseID string
	mu         sync.Mutex
	finished   bool
	sent       bool
	retire     bool // relay goroutine only: no acknowledgement before the grace period
}

func startOpenAIWSInterruptRead(ctx context.Context, client *coderws.Conn, lease *openAIWSConnLease, id string, timeout time.Duration) *openAIWSInterruptRead {
	readCtx, cancel := context.WithCancel(context.Background())
	r := &openAIWSInterruptRead{done: make(chan openAIWSClientReadResult, 1), cancel: cancel, responseID: id}
	go func() {
		defer cancel()
		var kind coderws.MessageType
		var raw []byte
		var err error
		for skipped := 0; ; skipped++ {
			kind, raw, err = client.Read(readCtx)
			target := openAIWSInterruptID(raw)
			if err != nil || target == "" || skipped >= 4 {
				break
			}
			r.mu.Lock()
			if r.finished || ctx.Err() != nil {
				r.mu.Unlock()
				break
			}
			if target != id {
				r.mu.Unlock()
				continue
			}
			if err = lease.WriteJSONWithContextTimeout(ctx, json.RawMessage(raw), timeout); err != nil {
				lease.MarkBroken()
			} else {
				r.sent = true
			}
			r.mu.Unlock()
			break
		}
		r.done <- openAIWSClientReadResult{messageType: kind, payload: raw, err: err}
	}()
	return r
}

// Serialize the end of the turn against writes so a late frame can never
// reach a different response or a different borrower of the pooled socket.
func (r *openAIWSInterruptRead) finish() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.finished = true
	return r.sent
}

func isOpenAIWSInterruptAck(kind string) bool {
	return kind == "response.interrupt.accepted" || kind == "response.interrupt.failed"
}

func (r *openAIWSInterruptRead) matchesAck(message []byte) bool {
	if r == nil || gjson.GetBytes(message, "response_id").Str != r.responseID {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sent
}

// A terminal event does not imply interrupt acceptance. The client may still
// be waiting for a distinct acknowledgement; never invent a success.
func interruptFailed(id string) []byte {
	frame, _ := json.Marshal(map[string]string{"type": "response.interrupt.failed", "response_id": id})
	return frame
}

func (r *openAIWSInterruptRead) drainAck(ctx context.Context, lease *openAIWSConnLease, write func([]byte) error) error {
	deadline, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for {
		frame, err := lease.ReadMessageContext(deadline)
		if err != nil || deadline.Err() != nil {
			break
		}
		kind := gjson.GetBytes(frame, "type").Str
		if isOpenAIWSInterruptAck(kind) {
			if r.matchesAck(frame) {
				return write(frame)
			}
			continue
		}
		if kind != "codex.rate_limits" && kind != "codex.response.metadata" && kind != "response.metadata" {
			break
		}
		if err := write(frame); err != nil {
			return err
		}
	}
	r.retire = true
	lease.MarkBroken()
	logOpenAIWSModeInfo("ingress_ws_interrupt_ack_missing")
	return write(interruptFailed(r.responseID))
}
