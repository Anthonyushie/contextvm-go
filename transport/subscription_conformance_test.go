package transport

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
)

// Tests of resource subscriptions, ported from the TypeScript SDK. CONFORMANCE.md lists every case.
//
// In TypeScript, all clients share one MCP session, so its transport remembers who subscribed to what.
// With us, each client has its own MCP session, and the MCP SDK remembers that.

const (
	alpha = "resource://alpha"
	beta  = "resource://beta"
)

// newResourceServer returns an MCP server whose clients can subscribe to any resource.
func newResourceServer() *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "Resource update server", Version: "1.0.0"}, &mcp.ServerOptions{
		SubscribeHandler:   func(context.Context, *mcp.SubscribeRequest) error { return nil },
		UnsubscribeHandler: func(context.Context, *mcp.UnsubscribeRequest) error { return nil },
		Capabilities:       &mcp.ServerCapabilities{Resources: &mcp.ResourceCapabilities{Subscribe: true}},
	})
}

func updateResource(t *testing.T, server *mcp.Server, uri string) {
	t.Helper()
	if err := server.ResourceUpdated(t.Context(), &mcp.ResourceUpdatedNotificationParams{URI: uri}); err != nil {
		t.Errorf("ResourceUpdated(%q): %v", uri, err)
	}
}

// subscription returns a request with this id. The method is "resources/subscribe" or
// "resources/unsubscribe".
func subscription(id int, method, uri string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":{"uri":%q}}`, id, method, uri)
}

func updated(uri string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"notifications/resources/updated","params":{"uri":%q}}`, uri)
}

// src/transport/nostr-server/subscription-store.test.ts: "tracks subscriptions idempotently", "removes
// subscriptions idempotently", "keeps unrelated subscriptions when one relationship is removed" and
// "matches only exact URIs when no sub-resource matcher is provided"
//
// src/transport/nostr-server/outbound-notification-broadcaster.test.ts: "routes resource updates only to
// subscribers", "does not broadcast resource updates for an unknown URI", "routes a resource update to
// every subscriber, and only those subscribers" and "does not fall back to generic broadcast when a
// resource URI is missing"
//
// src/transport/nostr-server/inbound-coordinator.test.ts: "records a subscription when subscribe is
// forwarded and removes it when unsubscribe is forwarded"
func TestConformanceSubscriptions_Routing(t *testing.T) {
	const (
		subscribe   = "resources/subscribe"
		unsubscribe = "resources/unsubscribe"
	)
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		opts.MCPServer = newResourceServer()
		_, serverKey := startServer(t, opts)
		clients := map[string]*peer{"a": newPeer(t, pool), "b": newPeer(t, pool)}
		for name, client := range clients { // so that both have a session
			client.send(t, serverKey, `{"jsonrpc":"2.0","id":0,"method":"ping"}`)
			client.expectAnswer(t, name, `{"jsonrpc":"2.0","id":0,"result":{}}`)
		}

		// A step has either a request from a client or an update.
		steps := []struct {
			client, method, uri string
			update              string
			want                []string // who receives the update
		}{
			{update: alpha},
			{client: "a", method: subscribe, uri: alpha},
			{update: alpha, want: []string{"a"}},
			{client: "a", method: subscribe, uri: alpha},
			{update: alpha, want: []string{"a"}}, // once, although it subscribed twice
			{update: beta},
			{update: alpha + "/child"},
			{update: alpha + "bet"},
			{update: ""},

			{client: "a", method: subscribe, uri: beta},
			{client: "b", method: subscribe, uri: alpha},
			{update: alpha, want: []string{"a", "b"}},
			{update: beta, want: []string{"a"}},

			{client: "a", method: unsubscribe, uri: alpha},
			{update: alpha, want: []string{"b"}},
			{update: beta, want: []string{"a"}},
			{client: "a", method: unsubscribe, uri: alpha},
			{update: alpha, want: []string{"b"}},
		}
		for i, step := range steps {
			if step.method != "" {
				client := clients[step.client]
				client.send(t, serverKey, subscription(i, step.method, step.uri))
				client.expectAnswer(t, fmt.Sprint("step ", i), answerTo(fmt.Sprint(i)))
				continue
			}
			updateResource(t, opts.MCPServer, step.update)
			for name, client := range clients {
				var want []string
				if slices.Contains(step.want, name) {
					want = []string{updated(step.update)}
				}
				if got := contents(client.receive(t)); !slices.Equal(got, want) {
					t.Errorf("step %d, update of %q: client %s received %q, want %q", i, step.update, name, got, want)
				}
			}
		}
	})
}

// expectAnswer fails unless the client receives content, and nothing else.
func (p *peer) expectAnswer(t *testing.T, step, content string) {
	t.Helper()
	if got := contents(p.receive(t)); !slices.Equal(got, []string{content}) {
		t.Errorf("%s: received %q, want %s", step, got, content)
	}
}

// src/transport/nostr-server/subscription-store.test.ts: "removes every subscription for an evicted client"
// and "clears every subscription"
func TestConformanceSubscriptions_ClosedSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		opts := serverOptions(t, pool)
		opts.MCPServer = newResourceServer()
		opts.MaxSessions = 2
		serverKey, err := opts.Signer.GetPublicKey(t.Context())
		if err != nil {
			t.Fatalf("GetPublicKey: %v", err)
		}
		server, err := NewServer(opts)
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan error, 1)
		go func() { ended <- server.Run(ctx) }()
		synctest.Wait() // until Run has subscribed

		a, b, c := newPeer(t, pool), newPeer(t, pool), newPeer(t, pool)
		subscribe := func(client *peer, uris ...string) {
			t.Helper()
			for i, uri := range uris {
				client.send(t, serverKey, subscription(i, "resources/subscribe", uri))
				client.expectAnswer(t, "subscribe", answerTo(fmt.Sprint(i)))
			}
		}
		// update fails unless exactly the clients in want receive an update of uri.
		update := func(when, uri string, want ...*peer) {
			t.Helper()
			updateResource(t, opts.MCPServer, uri)
			for name, client := range map[string]*peer{"a": a, "b": b, "c": c} {
				if got := len(client.receive(t)) == 1; got != slices.Contains(want, client) {
					t.Errorf("%s: client %s received the update of %s: %v", when, name, uri, got)
				}
			}
		}

		subscribe(a, alpha, beta)
		subscribe(b, alpha)
		update("both have a session", alpha, a, b)
		time.Sleep(time.Second)
		b.send(t, serverKey, `{"jsonrpc":"2.0","id":9,"method":"ping"}`)
		b.expectAnswer(t, "ping", `{"jsonrpc":"2.0","id":9,"result":{}}`)
		subscribe(c, "resource://other") // takes the place of a, which was unused for longest
		update("a was evicted", alpha, b)
		update("a was evicted", beta)

		stop()
		if err := <-ended; err != nil {
			t.Errorf("Run: %v", err)
		}
		update("the server stopped", alpha)
		update("the server stopped", "resource://other")
	})
}

// src/transport/nostr-server-transport.resource-updates.test.ts: "routes resources/updated only to clients
// subscribed to that resource"
//
// The clients of MCP 2026-07-28 subscribe in another way, which TypeScript does not know yet.
func TestConformanceServer_ResourceUpdates(t *testing.T) {
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				opts := serverOptions(t, pool)
				opts.MCPServer = newResourceServer()
				_, serverKey := startServer(t, opts)

				var mu sync.Mutex
				received := make(map[string][]string) // the updates, by the name of the client
				connect := func(name string) *mcp.ClientSession {
					client := mcp.NewClient(&mcp.Implementation{Name: name, Version: "1.0.0"}, &mcp.ClientOptions{
						ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
							mu.Lock()
							defer mu.Unlock()
							received[name] = append(received[name], req.Params.URI)
						},
					})
					transport := newTransport(t, testOptions(t, pool, serverKey))
					session, err := client.Connect(t.Context(), transport, &mcp.ClientSessionOptions{ProtocolVersion: version})
					if err != nil {
						t.Fatalf("Connect: %v", err)
					}
					return session
				}
				alphaClient, betaClient := connect("alpha"), connect("beta")
				defer alphaClient.Close()
				defer betaClient.Close()
				if err := alphaClient.Subscribe(t.Context(), &mcp.SubscribeParams{URI: alpha}); err != nil {
					t.Fatalf("Subscribe: %v", err)
				}
				if err := betaClient.Subscribe(t.Context(), &mcp.SubscribeParams{URI: beta}); err != nil {
					t.Fatalf("Subscribe: %v", err)
				}
				synctest.Wait()

				// update sends one, and fails unless the clients have received these in total.
				update := func(uri string, wantAlpha, wantBeta []string) {
					t.Helper()
					updateResource(t, opts.MCPServer, uri)
					time.Sleep(time.Second) // two equal updates in the same second would be the same event
					mu.Lock()
					defer mu.Unlock()
					if !slices.Equal(received["alpha"], wantAlpha) || !slices.Equal(received["beta"], wantBeta) {
						t.Errorf("after the update of %s, the clients have received %q, want %q and %q", uri, received, wantAlpha, wantBeta)
					}
				}
				update(alpha, []string{alpha}, nil)
				update("resource://alphabet/child", []string{alpha}, nil)
				update(beta, []string{alpha}, []string{beta})
				if err := alphaClient.Unsubscribe(t.Context(), &mcp.UnsubscribeParams{URI: alpha}); err != nil {
					t.Fatalf("Unsubscribe: %v", err)
				}
				synctest.Wait()
				update(alpha, []string{alpha}, []string{beta})
				update(beta, []string{alpha}, []string{beta, beta})
			})
		})
	}
}
