package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/transport"
)

const (
	// stopWait is how long an MCP server can take to end after its stdin closed. The TypeScript SDK
	// waits as long. Twice this time has to be less than core.ShutdownTimeout.
	stopWait = 2 * time.Second

	// handshakeTimeout is long, because a command like npx may have to download the MCP server first.
	handshakeTimeout = 2 * time.Minute

	// handshakeID is the id of our own initialize request. No client request is open at that time.
	handshakeID = "contextvm-go-gateway"

	handshakeParams = `{"protocolVersion":"` + core.StatelessProtocolVersion + `","capabilities":{},` +
		`"clientInfo":{"name":"contextvm-go-gateway","version":"1.0.0"}}`
)

// Gateway puts an MCP server that speaks over stdin and stdout on Nostr. Each client gets a process
// of its own, which ends when the client's session closes. The client's next request starts another.
type Gateway struct {
	// Command is the program and its arguments, for example
	// []string{"npx", "-y", "@modelcontextprotocol/server-everything"}.
	Command []string

	// Env holds environment variables for the program, each as "KEY=value". From our own environment
	// it gets only the basics, such as PATH and HOME. The rest can hold secrets, like the key of this
	// server, and some MCP servers show their environment to every client.
	Env []string

	// Server configures the Nostr side. The gateway sets MCPServer, OnSession and Upstream itself, so
	// leave them empty. MaxSessions is how many processes run at the same time, and its default is
	// core.GatewayMaxSessions. An announced server starts one more for a moment, to see what it offers.
	Server transport.ServerOptions
}

// Run serves clients until ctx ends. Then it stops every process and returns nil.
func (g *Gateway) Run(ctx context.Context) error {
	opts := g.Server
	switch {
	case len(g.Command) == 0:
		return errors.New("running gateway: Command is empty")
	case opts.MCPServer != nil || opts.OnSession != nil || opts.Upstream != nil:
		return errors.New("running gateway: MCPServer, OnSession and Upstream have to be empty")
	}
	if _, err := exec.LookPath(g.Command[0]); err != nil {
		return fmt.Errorf("running gateway: %w", err)
	}
	if opts.MaxSessions <= 0 {
		opts.MaxSessions = core.GatewayMaxSessions
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	opts.Upstream = g.command
	// When the server closes a session to make room, its process still needs a moment to end. So a
	// new session waits for a free place, and there are never more processes than places.
	places := make(chan struct{}, opts.MaxSessions)
	opts.OnSession = func(ctx context.Context, client nostr.PubKey, t mcp.Transport, stateless bool) error {
		select {
		case places <- struct{}{}:
			defer func() { <-places }()
		case <-ctx.Done():
			return nil
		}
		return g.serve(ctx, t, stateless, opts.Logger.With("client", client.Hex()))
	}

	server, err := transport.NewServer(opts)
	if err != nil {
		return fmt.Errorf("running gateway: %w", err)
	}
	return server.Run(ctx)
}

// command returns a transport that starts the MCP server. The process is killed when ctx ends.
func (g *Gateway) command(ctx context.Context) mcp.Transport {
	cmd := exec.CommandContext(ctx, g.Command[0], g.Command[1:]...)
	cmd.Env = append(basicEnv(), g.Env...)
	cmd.Stderr = os.Stderr
	return &mcp.CommandTransport{Command: cmd, TerminateDuration: stopWait}
}

// basicEnv returns the part of our environment that every program needs and that holds no secrets. It
// is the same as in the TypeScript MCP SDK.
func basicEnv() []string {
	names := []string{"HOME", "LOGNAME", "PATH", "SHELL", "TERM", "USER"}
	if runtime.GOOS == "windows" {
		names = []string{
			"APPDATA", "HOMEDRIVE", "HOMEPATH", "LOCALAPPDATA", "PATH", "PROCESSOR_ARCHITECTURE",
			"PROGRAMFILES", "SYSTEMDRIVE", "SYSTEMROOT", "TEMP", "USERNAME", "USERPROFILE",
		}
	}
	var env []string
	for _, name := range names {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// serve connects one client to an MCP server of its own, until ctx ends or that server stops. ctx
// ends when the client's connection closes.
func (g *Gateway) serve(ctx context.Context, t mcp.Transport, stateless bool, log *slog.Logger) error {
	client, err := t.Connect(ctx)
	if err != nil {
		return err
	}

	// The process does not end with ctx, because stop gives it the time to end by itself.
	processCtx, kill := context.WithCancel(context.WithoutCancel(ctx))
	defer kill()
	upstream, err := g.command(processCtx).Connect(ctx)
	if err != nil {
		return fmt.Errorf("starting the MCP server: %w", err)
	}
	if stateless {
		if err := handshake(ctx, upstream); err != nil {
			_ = stop(upstream, kill) // the handshake says more about what went wrong
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("starting a session with the MCP server: %w", err)
		}
	}

	pipeCtx, endPipes := context.WithCancel(ctx)
	defer endPipes()
	ended := make(chan error, 2)
	go func() { ended <- toUpstream(pipeCtx, client, upstream) }()
	go func() { ended <- toClient(pipeCtx, upstream, client, log) }()

	err = <-ended // one side is gone, so the other one has to go too
	endPipes()
	exit := stop(upstream, kill)
	<-ended
	if ctx.Err() != nil {
		return nil // the client's side ended first, which is normal
	}
	if exit != nil {
		return fmt.Errorf("the MCP server stopped: %w (%w)", err, exit)
	}
	return fmt.Errorf("the MCP server stopped: %w", err)
}

// stop ends the process behind upstream and returns how it exited. It closes the stdin of the process
// and waits for stopWait. Only then does it use force.
func stop(upstream mcp.Connection, kill context.CancelFunc) error {
	// Close can wait forever when the process no longer reads and a Write is stuck because of that.
	limit := time.AfterFunc(2*stopWait, kill)
	defer limit.Stop()
	return upstream.Close()
}

// toUpstream passes the client's messages on until one side closes or ctx ends.
func toUpstream(ctx context.Context, client, upstream mcp.Connection) error {
	for {
		msg, err := client.Read(ctx)
		if err != nil {
			return err
		}
		if err := upstream.Write(ctx, msg); err != nil {
			return err
		}
	}
}

// toClient passes the MCP server's messages on until one side closes or ctx ends.
func toClient(ctx context.Context, upstream, client mcp.Connection, log *slog.Logger) error {
	var answers sync.WaitGroup
	defer answers.Wait()
	for {
		msg, err := upstream.Read(ctx)
		if err != nil {
			return err
		}
		// Write waits until a relay has the message. One answer must not hold up the next one, so each
		// has its own goroutine, which ends when Write does. Other messages keep their order. In this way,
		// the progress of a request also stays before its answer.
		if core.IsResponse(msg) {
			answers.Go(func() { write(ctx, client, msg, log) })
			continue
		}
		write(ctx, client, msg, log)
	}
}

// write sends one message to the client. If that fails, only this message is lost. When the client's
// connection has closed, ctx ends too.
func write(ctx context.Context, client mcp.Connection, msg jsonrpc.Message, log *slog.Logger) {
	if err := client.Write(ctx, msg); err != nil && ctx.Err() == nil {
		log.Debug("dropped a message from the MCP server", "method", core.Method(msg), "error", err)
	}
}

// handshake starts a session with the MCP server for a client that skipped the handshake. The client
// does not get the answer, because it has not asked for it.
func handshake(ctx context.Context, upstream mcp.Connection) error {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	id, err := jsonrpc.MakeID(handshakeID)
	if err != nil {
		return err
	}
	initialize := &jsonrpc.Request{ID: id, Method: core.MethodInitialize, Params: json.RawMessage(handshakeParams)}
	if err := upstream.Write(ctx, initialize); err != nil {
		return fmt.Errorf("sending initialize: %w", err)
	}
	for {
		msg, err := upstream.Read(ctx)
		if err != nil {
			return fmt.Errorf("waiting for the answer to initialize: %w", err)
		}
		response, ok := msg.(*jsonrpc.Response)
		if !ok || response.ID != id {
			continue // for example a log message, which means nothing to the client yet
		}
		if response.Error != nil {
			return fmt.Errorf("the MCP server refused initialize: %w", response.Error)
		}
		return upstream.Write(ctx, &jsonrpc.Request{Method: core.MethodInitialized})
	}
}
