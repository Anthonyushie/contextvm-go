package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/transport"
)

// closeWait is how long Run waits for both sides to close. Only a stuck stdin or stdout takes longer.
const closeWait = time.Second

// Run passes messages between a local MCP client and the server that remote describes. For a client
// that started this program, local is an mcp.StdioTransport.
//
// Run returns nil when the local client closes its side or ctx ends, and an error when the connection
// to the server ends. It closes both connections, but not remote.Pool.
//
// With an mcp.StdioTransport, nothing else may write to stdout, because the client reads MCP messages
// there. So remote.Logger has to write somewhere else. The default logger writes to stderr.
func Run(ctx context.Context, local mcp.Transport, remote transport.ClientOptions) error {
	if local == nil {
		return errors.New("running proxy: local is missing")
	}
	if remote.Logger == nil {
		remote.Logger = slog.Default()
	}
	log := remote.Logger
	clientTransport, err := transport.NewClientTransport(remote)
	if err != nil {
		return fmt.Errorf("running proxy: %w", err)
	}

	server, err := clientTransport.Connect(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("running proxy: %w", err)
	}
	client, err := local.Connect(ctx)
	if err != nil {
		_ = server.Close()
		return fmt.Errorf("running proxy: connecting to the local client: %w", err)
	}
	log.Info("proxy is running", "server", remote.ServerPubKey.Hex(), "relays", remote.Relays)

	pipeCtx, endPipes := context.WithCancel(ctx)
	defer endPipes()
	ended := make(chan error, 2)
	go func() { ended <- toServer(pipeCtx, client, server, log) }()
	go func() { ended <- toClient(pipeCtx, server, client, log) }()

	err = <-ended // one side is gone, so the other one has to go too
	endPipes()
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = server.Close() // we no longer need either side, so it does not matter how they close
		_ = client.Close()
		<-ended
	}()
	select {
	case <-closed:
	case <-time.After(closeWait):
		// On Windows, closing stdin waits for more input. Writing to stdout waits for a client that no
		// longer reads. Both only stop with the program, so do not keep it from ending.
	}
	if ctx.Err() != nil || err == nil {
		return nil
	}
	return fmt.Errorf("running proxy: %w", err)
}

// toServer passes the local client's messages on until the client closes its side or ctx ends.
func toServer(ctx context.Context, client, server mcp.Connection, log *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	var requests sync.WaitGroup
	defer requests.Wait()
	defer cancel() // runs first: nobody waits for the answers any more
	for {
		msg, err := client.Read(ctx)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading from the local client: %w", err)
		}
		// Write waits until a relay has the message. One request must not hold up the next one, so each
		// has its own goroutine, which ends when Write does. Other messages keep their order: the server
		// has to get notifications/initialized before the requests that follow it.
		if core.IsRequest(msg) {
			requests.Go(func() { send(ctx, client, server, msg, log) })
			continue
		}
		send(ctx, client, server, msg, log)
	}
}

// send passes one message on to the server. If that fails, only this message is lost. When the
// connection to the server has closed, toClient notices that too.
func send(ctx context.Context, client, server mcp.Connection, msg jsonrpc.Message, log *slog.Logger) {
	err := server.Write(ctx, msg)
	if err == nil || ctx.Err() != nil || errors.Is(err, mcp.ErrConnectionClosed) {
		return
	}
	log.Warn("could not send a message to the server", "method", core.Method(msg), "error", err)
	if !core.IsRequest(msg) {
		return
	}
	// Without an answer, the client would wait for one until its own timeout.
	answer := &jsonrpc.Response{ID: core.RequestID(msg), Error: &jsonrpc.Error{
		Code:    core.CodeServerError,
		Message: fmt.Sprintf("the proxy could not send the request: %v", err),
	}}
	if err := client.Write(ctx, answer); err != nil && ctx.Err() == nil {
		log.Debug("could not answer the local client", "error", err)
	}
}

// toClient passes the server's messages on until one side closes or ctx ends.
func toClient(ctx context.Context, server, client mcp.Connection, log *slog.Logger) error {
	for {
		msg, err := server.Read(ctx)
		if err != nil {
			return fmt.Errorf("the connection to the server ended: %w", err)
		}
		if err := client.Write(ctx, msg); err != nil {
			// The local client is gone. It does not matter which of our two pipes notices that first.
			log.Debug("could not write to the local client", "error", err)
			return nil
		}
	}
}
