package transport

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/Anthonyushie/contextvm-go/core"
)

// answerHandshake handles msg here if it belongs to the handshake that a stateless client
// skips. It returns false for every other message. Those have to go to the server.
func (c *clientConn) answerHandshake(ctx context.Context, msg jsonrpc.Message) (bool, error) {
	if core.IsNotification(msg) && core.Method(msg) == core.MethodInitialized {
		return true, nil // nobody waits for an answer
	}
	if !core.IsRequest(msg) {
		return false, nil
	}

	answer := &jsonrpc.Response{ID: core.RequestID(msg)}
	switch core.Method(msg) {
	case core.MethodInitialize:
		answer.Result = json.RawMessage(core.EmulatedInitializeResult)
	case core.MethodDiscover:
		// Client.Connect asks this first, to find out if the server knows MCP 2026-07-28.
		// After any error it sends initialize for MCP 2025-11-25, which we can answer.
		answer.Error = &jsonrpc.Error{
			Code:    jsonrpc.CodeMethodNotFound,
			Message: core.MethodDiscover + " is not available in stateless mode",
		}
	default:
		return false, nil
	}
	select {
	case c.inbound <- answer:
		return true, nil
	case <-ctx.Done(): // the buffer is full, because nobody calls Read
		return true, ctx.Err()
	}
}
