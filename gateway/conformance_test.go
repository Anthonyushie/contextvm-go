package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/proxy"
	"github.com/Anthonyushie/contextvm-go/transport"
)

// Tests ported from the TypeScript SDK. CONFORMANCE.md lists every case. The cases of the proxy are here
// too, because they need a gateway with an MCP server behind it.

// tsVersion is the MCP version of the TypeScript tests. Its clients begin with initialize.
const tsVersion = "2025-11-25"

func listTools(t *testing.T, session *mcp.ClientSession) []*mcp.Tool {
	t.Helper()
	result, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	return result.Tools
}

func findTool(tools []*mcp.Tool, name string) *mcp.Tool {
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	return nil
}

// add calls the tool add. Unlike call, it can be used in any goroutine.
func add(ctx context.Context, session *mcp.ClientSession, a, b int) (string, error) {
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "add", Arguments: map[string]any{"a": a, "b": b}})
	if err != nil {
		return "", err
	}
	if len(result.Content) != 1 {
		return "", errors.New("the result does not have exactly one content")
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		return "", errors.New("the result is not text")
	}
	return text.Text, nil
}

// src/gateway/gateway.test.ts: "should connect to gateway and initialize" and "should list tools through gateway"
func TestConformanceGateway_Session(t *testing.T) {
	t.Parallel()
	r := start(t, Gateway{Server: transport.ServerOptions{Info: core.ServerInfo{Name: "Test Server", Website: "http://localhost"}}})
	session := openSession(t, newTransport(t, r.clientOptions(t)), tsVersion)
	if got := session.InitializeResult().ServerInfo.Name; got != "test-server" {
		t.Errorf("the session is with %q, want the MCP server behind the gateway, test-server", got)
	}
	if tools := listTools(t, session); findTool(tools, "add") == nil {
		t.Errorf("the client sees the tools %v, want add among them", tools)
	}
	r.checkStopped(t)
}

// src/gateway/gateway-per-client.test.ts: "should create a distinct MCP transport per client pubkey"
func TestConformanceGateway_ProcessPerClient(t *testing.T) {
	t.Parallel()
	r := start(t, Gateway{Server: transport.ServerOptions{MaxSessions: 10}})
	for i := range 2 {
		session := openSession(t, newTransport(t, r.clientOptions(t)), tsVersion)
		if tools := listTools(t, session); findTool(tools, "add") == nil {
			t.Errorf("client %d sees the tools %v, want add among them", i+1, tools)
		}
	}
	if got := countFiles(t, r.started); got != 2 {
		t.Errorf("the gateway started %d processes for 2 clients", got)
	}
	r.checkStopped(t)
}

// src/gateway/gateway-per-client.test.ts: "should close per-client MCP transport when Nostr session is evicted"
func TestConformanceGateway_Eviction(t *testing.T) {
	t.Parallel()
	r := start(t, Gateway{Server: transport.ServerOptions{MaxSessions: 1}})
	var pids []string
	for range 2 {
		session := openSession(t, newTransport(t, r.clientOptions(t)), tsVersion)
		pids = append(pids, call(t, session, "pid", nil))
	}
	// The second client only got its process after the first one had ended, so there is nothing to wait for.
	if _, err := os.Stat(filepath.Join(r.dir, pids[0])); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the evicted client's process still runs (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(r.dir, pids[1])); err != nil {
		t.Errorf("the second client's process does not run: %v", err)
	}
	r.checkStopped(t)
}

// src/gateway/gateway-per-client.test.ts: "should recreate transport on client re-initialization"
//
// TypeScript waits for more than a second before the client comes back, because the server would take the
// same initialize event for a copy. Our events are never the same.
func TestConformanceGateway_Reconnect(t *testing.T) {
	t.Parallel()
	r := start(t, Gateway{Server: transport.ServerOptions{MaxSessions: 10}})
	client := r.clientOptions(t)
	var pids []string
	for i := range 2 {
		session := openSession(t, newTransport(t, client), tsVersion)
		if tools := listTools(t, session); findTool(tools, "add") == nil {
			t.Errorf("connection %d sees the tools %v, want add among them", i+1, tools)
		}
		pids = append(pids, call(t, session, "pid", nil))
		if err := session.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}
	if got := countFiles(t, r.started); got != 2 || pids[0] == pids[1] {
		t.Errorf("the client connected twice and got the processes %v, and the gateway started %d; want 2", pids, got)
	}
	r.checkStopped(t)
}

// src/gateway/gateway-concurrency.test.ts: "should handle concurrent client connections" and "should handle
// concurrent tool calls and properly correlate requests and responses"
func TestConformanceGateway_ConcurrentClients(t *testing.T) {
	t.Parallel()
	const clients = 5
	r := start(t, Gateway{})
	var transports []*transport.ClientTransport
	for range clients {
		transports = append(transports, newTransport(t, r.clientOptions(t)))
	}

	sessions := make([]*mcp.ClientSession, clients)
	var wg sync.WaitGroup
	for i := range clients {
		wg.Go(func() {
			client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
			session, err := client.Connect(t.Context(), transports[i], &mcp.ClientSessionOptions{ProtocolVersion: tsVersion})
			if err != nil {
				t.Errorf("client %d: Connect: %v", i, err)
				return
			}
			sessions[i] = session
			if result, err := session.ListTools(t.Context(), nil); err != nil || findTool(result.Tools, "add") == nil {
				t.Errorf("client %d does not see the tool add: %v", i, err)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}

	// All clients use the same request ids, so only the gateway knows which answer is for whom.
	for i, session := range sessions {
		wg.Go(func() {
			a, b := i+1, (i+1)*10
			if got, err := add(t.Context(), session, a, b); err != nil || got != strconv.Itoa(a+b) {
				t.Errorf("client %d: %d + %d = %q (%v)", i, a, b, got, err)
			}
		})
	}
	wg.Wait()
	for i, session := range sessions {
		if err := session.Close(); err != nil {
			t.Errorf("client %d: Close: %v", i, err)
		}
	}
	r.checkStopped(t)
}

// src/gateway/gateway-dispatch.test.ts: "forwards a request to the MCP server exactly once"
func TestConformanceGateway_Dispatch(t *testing.T) {
	t.Parallel()
	r := start(t, Gateway{})
	session := r.connect(t, false, tsVersion)
	// The tool returns how often it ran. A request that arrived twice would make a later answer too high.
	for i := range 3 {
		if got, want := call(t, session, "count", nil), strconv.Itoa(i+1); got != want {
			t.Errorf("after %s calls, the tool ran %s times", want, got)
		}
	}
}

// src/gateway/gateway-announcement.test.ts: "should publish announcement events when announcementMcpTransport
// is provided" and "should start and close the dedicated announcement transport during gateway lifecycle"
func TestConformanceGateway_Announcement(t *testing.T) {
	t.Parallel()
	r := start(t, Gateway{Server: transport.ServerOptions{
		Announced: true, NoRelayList: true, Info: core.ServerInfo{Name: "Test Server", Website: "http://localhost"},
	}})
	contents := r.announcements(t, core.KindServerAnnouncement, core.KindToolsList, core.KindResourcesList,
		core.KindResourceTemplatesList, core.KindPromptsList)
	if len(contents) != 5 {
		t.Errorf("announced %d kinds, want 5", len(contents))
	}

	for begin := time.Now(); countFiles(t, r.dir) > 0; time.Sleep(20 * time.Millisecond) {
		if time.Since(begin) > 10*time.Second {
			t.Fatal("the process for the announcements still runs")
		}
	}
	if got := countFiles(t, r.started); got != 1 {
		t.Errorf("the gateway started %d processes to announce the server, want 1", got)
	}

	// A client does not get the process that the announcements used.
	call(t, r.connect(t, false, tsVersion), "pid", nil)
	if got := countFiles(t, r.started); got != 2 {
		t.Errorf("the gateway started %d processes for the announcements and one client, want 2", got)
	}
	r.checkStopped(t)
}

// src/proxy/proxy-gateway-e2e.test.ts: all cases. An MCP client talks to a proxy as if over stdin and stdout,
// and the proxy to a gateway.
func TestConformanceProxy_Gateway(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string // of the TypeScript case
		check func(t *testing.T, session *mcp.ClientSession)
	}{
		{name: "should connect through proxy to gateway and initialize", check: func(t *testing.T, session *mcp.ClientSession) {
			if got := session.InitializeResult().ServerInfo.Name; got != "test-server" {
				t.Errorf("the session is with %q, want the MCP server behind the gateway, test-server", got)
			}
		}},
		{name: "should list tools through proxy-gateway chain", check: func(t *testing.T, session *mcp.ClientSession) {
			tool := findTool(listTools(t, session), "add")
			if tool == nil || tool.Title != "Addition Tool" || tool.Description != "Add two numbers" {
				t.Errorf("the tool add is %+v, want it with its title and description", tool)
			}
		}},
		{name: "should call tool through proxy-gateway chain", check: func(t *testing.T, session *mcp.ClientSession) {
			if got, err := add(t.Context(), session, 5, 3); err != nil || got != "8" {
				t.Errorf("5 + 3 = %q (%v)", got, err)
			}
		}},
		{name: "should list resources through proxy-gateway chain", check: func(t *testing.T, session *mcp.ClientSession) {
			result, err := session.ListResourceTemplates(t.Context(), nil)
			if err != nil || len(result.ResourceTemplates) != 1 {
				t.Errorf("the client sees the resource templates %+v (%v), want one", result, err)
			}
		}},
		{name: "should read resource through proxy-gateway chain", check: func(t *testing.T, session *mcp.ClientSession) {
			const uri = "greeting://World"
			result, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: uri})
			if err != nil {
				t.Fatalf("ReadResource: %v", err)
			}
			if len(result.Contents) != 1 || result.Contents[0].URI != uri || result.Contents[0].Text != "Hello, World!" {
				t.Errorf("%s has %+v, want Hello, World!", uri, result.Contents)
			}
		}},
		{name: "should handle multiple concurrent requests through proxy-gateway chain", check: func(t *testing.T, session *mcp.ClientSession) {
			var wg sync.WaitGroup
			wg.Go(func() {
				if result, err := session.ListTools(t.Context(), nil); err != nil || findTool(result.Tools, "add") == nil {
					t.Errorf("the client does not see the tool add: %v", err)
				}
			})
			wg.Go(func() {
				if result, err := session.ListResourceTemplates(t.Context(), nil); err != nil || len(result.ResourceTemplates) != 1 {
					t.Errorf("the client sees the resource templates %+v (%v), want one", result, err)
				}
			})
			for _, a := range []int{1, 10} {
				wg.Go(func() {
					if got, err := add(t.Context(), session, a, 2*a); err != nil || got != strconv.Itoa(3*a) {
						t.Errorf("%d + %d = %q (%v)", a, 2*a, got, err)
					}
				})
			}
			wg.Wait()
		}},
		{name: "should handle error cases through proxy-gateway chain", check: func(t *testing.T, session *mcp.ClientSession) {
			_, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "nonexistent-tool"})
			var refused *jsonrpc.Error
			if !errors.As(err, &refused) || refused.Code != jsonrpc.CodeInvalidParams {
				t.Errorf("calling a tool that does not exist returned %v, want the MCP server's error", err)
			}
		}},
	}

	r := start(t, Gateway{})
	remote := r.clientOptions(t) // every proxy has the same key, as in TypeScript
	remote.Encryption, remote.Logger = core.EncryptionDisabled, slog.New(slog.DiscardHandler)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdin, toStdin := io.Pipe()
			fromStdout, stdout := io.Pipe()
			result := make(chan error, 1)
			go func() { result <- proxy.Run(t.Context(), &mcp.IOTransport{Reader: stdin, Writer: stdout}, remote) }()
			session := openSession(t, &mcp.IOTransport{Reader: fromStdout, Writer: toStdin}, tsVersion)
			tt.check(t, session)
			if err := session.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
			if err := <-result; err != nil {
				t.Errorf("the proxy's Run: %v", err)
			}
		})
	}
	if got := countFiles(t, r.started); got != len(tests) {
		t.Errorf("the gateway started %d processes, want one for each of the %d handshakes", got, len(tests))
	}
	r.checkStopped(t)
}
