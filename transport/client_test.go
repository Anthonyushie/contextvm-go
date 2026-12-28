package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
)

// The tests run inside synctest.Test. Its clock is fake, so timeouts take no real
// time, and it fails when a goroutine is still running at the end of a test.

var testURLs = []string{"ws://test"}

// peer is a key pair with a relay subscription, used without our transport code.
type peer struct {
	pool   relay.Pool
	signer nostr.Keyer
	pubKey nostr.PubKey
	events <-chan nostr.Event // events addressed to the peer
}

func newPeer(t *testing.T, pool relay.Pool) *peer {
	t.Helper()
	k, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	pubKey, err := k.GetPublicKey(t.Context())
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}
	events, err := pool.Subscribe(t.Context(), testURLs, nostr.Filter{Tags: nostr.TagMap{"p": {pubKey.Hex()}}})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	return &peer{pool: pool, signer: k, pubKey: pubKey, events: events}
}

// event returns a signed event for the author of request.
func (p *peer) event(t *testing.T, request nostr.Event, kind int, content string, tags ...[]string) nostr.Event {
	t.Helper()
	template := core.NewMessageTemplate(request.PubKey.Hex(), content, tags...)
	template.Kind = kind
	evt, err := signer.Sign(t.Context(), p.signer, template)
	if err != nil {
		t.Errorf("Sign: %v", err)
	}
	return evt
}

// serve starts a goroutine that publishes the events that answer returns for each
// event the peer receives. It ends with the test.
func (p *peer) serve(t *testing.T, answer func(evt nostr.Event) []nostr.Event) {
	go func() {
		for evt := range p.events {
			for _, reply := range answer(evt) {
				if err := p.pool.Publish(t.Context(), testURLs, reply); err != nil {
					t.Errorf("the fake server could not publish: %v", err)
				}
			}
		}
	}()
}

func eTag(evt nostr.Event) []string { return []string{"e", evt.ID.Hex()} }

func testOptions(t *testing.T, pool relay.Pool, server nostr.PubKey) ClientOptions {
	t.Helper()
	k, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	return ClientOptions{
		Signer:       k,
		Pool:         pool,
		Relays:       testURLs,
		ServerPubKey: server,
		Encryption:   core.EncryptionDisabled,
		Logger:       slog.New(slog.DiscardHandler),
	}
}

func newTransport(t *testing.T, opts ClientOptions) *ClientTransport {
	t.Helper()
	transport, err := NewClientTransport(opts)
	if err != nil {
		t.Fatalf("NewClientTransport: %v", err)
	}
	return transport
}

// withoutNonce returns the tags of a message from the client without its nonce, which has to be
// the last tag. Every nonce is different, so tests cannot compare it.
func withoutNonce(t *testing.T, evt nostr.Event) nostr.Tags {
	t.Helper()
	last := len(evt.Tags) - 1
	if last < 0 || len(evt.Tags[last]) != 2 || evt.Tags[last][0] != core.TagNonce || evt.Tags[last][1] == "" {
		t.Errorf("the message has the tags %v, want a nonce at the end", evt.Tags)
		return evt.Tags
	}
	return evt.Tags[:last]
}

// connect connects transport and closes the connection when the test ends.
func connect(t *testing.T, transport *ClientTransport) mcp.Connection {
	t.Helper()
	conn, err := transport.Connect(t.Context())
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func decode(t *testing.T, content string) jsonrpc.Message {
	t.Helper()
	msg, err := core.DecodeContent(content)
	if err != nil {
		t.Fatalf("DecodeContent(%s): %v", content, err)
	}
	return msg
}

func write(t *testing.T, conn mcp.Connection, content string) {
	t.Helper()
	if err := conn.Write(t.Context(), decode(t, content)); err != nil {
		t.Fatalf("Write(%s): %v", content, err)
	}
}

// readAll returns the messages that arrive until one second passes without any.
func readAll(t *testing.T, conn mcp.Connection) []string {
	t.Helper()
	var got []string
	for {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		msg, err := conn.Read(ctx)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			return got
		}
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		content, err := core.EncodeContent(msg)
		if err != nil {
			t.Fatalf("EncodeContent: %v", err)
		}
		got = append(got, content)
	}
}

const (
	request       = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	response      = `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`
	errorResponse = `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"method not found"}}`
	notification  = `{"jsonrpc":"2.0","method":"notifications/message"}`
	serverRequest = `{"jsonrpc":"2.0","id":7,"method":"roots/list"}`
)

func TestNewClientTransportChecksOptions(t *testing.T) {
	tests := []struct {
		name    string
		change  func(*ClientOptions)
		wantErr string // empty if the options are valid
	}{
		{name: "valid", change: func(o *ClientOptions) {}},
		{name: "no signer", change: func(o *ClientOptions) { o.Signer = nil }, wantErr: "Signer"},
		{name: "no pool", change: func(o *ClientOptions) { o.Pool = nil }, wantErr: "Pool"},
		{name: "no relays", change: func(o *ClientOptions) { o.Relays = nil }, wantErr: "Relays"},
		{name: "no server", change: func(o *ClientOptions) { o.ServerPubKey = nostr.PubKey{} }, wantErr: "ServerPubKey"},
		{name: "stateless", change: func(o *ClientOptions) { o.Stateless = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := testOptions(t, memrelay.New(), nostr.Generate().Public())
			tt.change(&opts)
			transport, err := NewClientTransport(opts)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("NewClientTransport: %v", err)
				}
				if transport.opts.Timeout != 30*time.Second {
					t.Errorf("default timeout = %v, want 30s", transport.opts.Timeout)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want one that mentions %q", err, tt.wantErr)
			}
		})
	}
}

func TestClientReceives(t *testing.T) {
	unknown := []string{"e", nostr.ID{7}.Hex()}
	tests := []struct {
		name  string
		reply func(t *testing.T, server, stranger *peer, req nostr.Event) []nostr.Event
		want  []string
	}{
		{
			name: "response with the right e tag",
			reply: func(t *testing.T, server, stranger *peer, req nostr.Event) []nostr.Event {
				return []nostr.Event{server.event(t, req, core.KindMessage, response, eTag(req))}
			},
			want: []string{response},
		},
		{
			name: "error response with the right e tag",
			reply: func(t *testing.T, server, stranger *peer, req nostr.Event) []nostr.Event {
				return []nostr.Event{server.event(t, req, core.KindMessage, errorResponse, eTag(req))}
			},
			want: []string{errorResponse},
		},
		{
			name: "response without an e tag",
			reply: func(t *testing.T, server, stranger *peer, req nostr.Event) []nostr.Event {
				return []nostr.Event{server.event(t, req, core.KindMessage, response)}
			},
		},
		{
			name: "response with an unknown e tag",
			reply: func(t *testing.T, server, stranger *peer, req nostr.Event) []nostr.Event {
				return []nostr.Event{server.event(t, req, core.KindMessage, response, unknown)}
			},
		},
		{
			name: "response from another pubkey, then from the server",
			reply: func(t *testing.T, server, stranger *peer, req nostr.Event) []nostr.Event {
				return []nostr.Event{
					stranger.event(t, req, core.KindMessage, errorResponse, eTag(req)),
					server.event(t, req, core.KindMessage, response, eTag(req)),
				}
			},
			want: []string{response},
		},
		{
			name: "two responses to one request",
			reply: func(t *testing.T, server, stranger *peer, req nostr.Event) []nostr.Event {
				return []nostr.Event{
					server.event(t, req, core.KindMessage, response, eTag(req)),
					server.event(t, req, core.KindMessage, errorResponse, eTag(req)),
				}
			},
			want: []string{response},
		},
		{
			name: "response with another JSON-RPC id",
			reply: func(t *testing.T, server, stranger *peer, req nostr.Event) []nostr.Event {
				content := strings.Replace(response, `"id":1`, `"id":"other"`, 1)
				return []nostr.Event{server.event(t, req, core.KindMessage, content, eTag(req))}
			},
			want: []string{response},
		},
		{
			name: "notifications",
			reply: func(t *testing.T, server, stranger *peer, req nostr.Event) []nostr.Event {
				return []nostr.Event{
					stranger.event(t, req, core.KindMessage, notification),
					server.event(t, req, core.KindMessage, notification, unknown),
					server.event(t, req, core.KindMessage, notification),
					server.event(t, req, core.KindMessage, notification, eTag(req)),
				}
			},
			want: []string{notification, notification},
		},
		{
			name: "request from the server",
			reply: func(t *testing.T, server, stranger *peer, req nostr.Event) []nostr.Event {
				return []nostr.Event{server.event(t, req, core.KindMessage, serverRequest)}
			},
			want: []string{serverRequest},
		},
		{
			name: "gift wraps and invalid content",
			reply: func(t *testing.T, server, stranger *peer, req nostr.Event) []nostr.Event {
				return []nostr.Event{
					server.event(t, req, core.KindGiftWrap, response, eTag(req)),
					server.event(t, req, core.KindEphemeralGiftWrap, response, eTag(req)),
					server.event(t, req, core.KindMessage, "not JSON", eTag(req)),
					server.event(t, req, core.KindMessage, `{"jsonrpc":"2.0"}`, eTag(req)),
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server, stranger := newPeer(t, pool), newPeer(t, pool)
				server.serve(t, func(req nostr.Event) []nostr.Event {
					return tt.reply(t, server, stranger, req)
				})
				conn := connect(t, newTransport(t, testOptions(t, pool, server.pubKey)))

				write(t, conn, request)
				if got := readAll(t, conn); !slices.Equal(got, tt.want) {
					t.Errorf("received %q, want %q", got, tt.want)
				}
			})
		})
	}
}

// twicePool delivers every event twice.
type twicePool struct{ relay.Pool }

func (p twicePool) Subscribe(ctx context.Context, urls []string, f nostr.Filter) (<-chan nostr.Event, error) {
	events, err := p.Pool.Subscribe(ctx, urls, f)
	if err != nil {
		return nil, err
	}
	twice := make(chan nostr.Event)
	go func() {
		defer close(twice)
		for evt := range events {
			for range 2 {
				select {
				case twice <- evt:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return twice, nil
}

func TestClientHandlesDuplicatesOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		server := newPeer(t, pool)
		server.serve(t, func(req nostr.Event) []nostr.Event {
			return []nostr.Event{
				server.event(t, req, core.KindMessage, notification),
				server.event(t, req, core.KindMessage, serverRequest),
				server.event(t, req, core.KindMessage, response, eTag(req)),
			}
		})
		conn := connect(t, newTransport(t, testOptions(t, twicePool{pool}, server.pubKey)))

		write(t, conn, request)
		want := []string{notification, serverRequest, response}
		if got := readAll(t, conn); !slices.Equal(got, want) {
			t.Errorf("received %q, want %q", got, want)
		}
	})
}

func TestClientSends(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		server := newPeer(t, pool)
		opts := testOptions(t, pool, server.pubKey)
		opts.Encryption = core.EncryptionOptional
		transport := newTransport(t, opts)
		conn := connect(t, transport)
		clientKey, err := transport.opts.Signer.GetPublicKey(t.Context())
		if err != nil {
			t.Fatalf("GetPublicKey: %v", err)
		}

		// A request from the server, for the client to answer.
		question := server.event(t, nostr.Event{PubKey: clientKey}, core.KindMessage, serverRequest)
		if err := pool.Publish(t.Context(), testURLs, question); err != nil {
			t.Fatalf("Publish: %v", err)
		}
		if got := readAll(t, conn); !slices.Equal(got, []string{serverRequest}) {
			t.Fatalf("received %q, want the request from the server", got)
		}

		toServer := nostr.Tag{"p", server.pubKey.Hex()}
		steps := []struct {
			name     string
			content  string
			wantTags nostr.Tags
		}{
			{"notification", notification, nostr.Tags{toServer}},
			{"first request", request, nostr.Tags{toServer, {"support_encryption"}, {"support_encryption_ephemeral"}}},
			{"second request", `{"jsonrpc":"2.0","id":2,"method":"ping"}`, nostr.Tags{toServer}},
			{"response", `{"jsonrpc":"2.0","id":7,"result":{"roots":[]}}`, nostr.Tags{toServer, eTag(question)}},
		}
		for _, step := range steps {
			write(t, conn, step.content)
			evt, wrapKind := server.open(t, <-server.events)
			if wrapKind != core.KindGiftWrap || evt.PubKey != clientKey || evt.Content != step.content {
				t.Errorf("%s: sent %v", step.name, evt)
			}
			if tags := withoutNonce(t, evt); !reflect.DeepEqual(tags, step.wantTags) {
				t.Errorf("%s: tags = %v, want %v", step.name, tags, step.wantTags)
			}
		}

		// The request from the server is answered now, so a second answer has no target.
		if err := conn.Write(t.Context(), decode(t, `{"jsonrpc":"2.0","id":7,"result":{}}`)); err == nil {
			t.Error("a second response to the same request was sent")
		}
	})
}

func TestClientConcurrentWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const writers = 2 * inboundBuffer
		pool := memrelay.New()
		server := newPeer(t, pool)
		server.serve(t, func(req nostr.Event) []nostr.Event {
			content := strings.Replace(req.Content, `"method":"ping"`, `"result":{}`, 1)
			return []nostr.Event{server.event(t, req, core.KindMessage, content, eTag(req))}
		})
		conn := connect(t, newTransport(t, testOptions(t, pool, server.pubKey)))

		var wg sync.WaitGroup
		var want []string
		for i := range writers {
			want = append(want, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{}}`, i))
			msg := decode(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"ping"}`, i))
			wg.Go(func() {
				if err := conn.Write(t.Context(), msg); err != nil {
					t.Errorf("Write: %v", err)
				}
			})
		}
		wg.Wait()

		got := readAll(t, conn)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("received %d responses %q, want one for each of the %d requests", len(got), got, writers)
		}
	})
}

func TestClientRequestTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		server := newPeer(t, pool)
		server.serve(t, func(req nostr.Event) []nostr.Event {
			time.Sleep(6 * time.Second)
			return []nostr.Event{server.event(t, req, core.KindMessage, response, eTag(req))}
		})
		opts := testOptions(t, pool, server.pubKey)
		opts.Timeout = 5 * time.Second
		conn := connect(t, newTransport(t, opts))

		start := time.Now()
		write(t, conn, request)
		msg, err := conn.Read(t.Context())
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if waited := time.Since(start); waited != opts.Timeout {
			t.Errorf("the request expired after %v, want %v", waited, opts.Timeout)
		}
		resp, ok := msg.(*jsonrpc.Response)
		var respErr *jsonrpc.Error
		if !ok || resp.ID.Raw() != int64(1) || !errors.As(resp.Error, &respErr) || respErr.Code != codeRequestTimeout {
			t.Errorf("received %+v, want a timeout error for request 1", msg)
		}

		time.Sleep(2 * time.Second)
		if got := readAll(t, conn); len(got) != 0 {
			t.Errorf("received %q after the request expired", got)
		}
	})
}

// flakyPool refuses to publish while down is true.
type flakyPool struct {
	relay.Pool
	down bool
}

func (p *flakyPool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	if p.down {
		return errors.New("no relay accepted the event")
	}
	return p.Pool.Publish(ctx, urls, evt)
}

func TestClientFailedPublish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := &flakyPool{Pool: memrelay.New(), down: true}
		server := newPeer(t, pool)
		transport := newTransport(t, testOptions(t, pool, server.pubKey))
		conn := connect(t, transport)

		err := conn.Write(t.Context(), decode(t, request))
		if !errors.Is(err, errRejected) || !strings.Contains(err.Error(), "no relay accepted the event") {
			t.Errorf("Write error = %v, want errRejected with the cause", err)
		}
		time.Sleep(2 * transport.opts.Timeout)
		if got := readAll(t, conn); len(got) != 0 {
			t.Errorf("received %q for a request that was never sent", got)
		}

		pool.down = false
		write(t, conn, request)
		if evt := <-server.events; evt.Content != request {
			t.Errorf("sent %q, want %q", evt.Content, request)
		}
	})
}

// unconfirmedPool publishes events but never gets a confirmation from the relay.
type unconfirmedPool struct{ relay.Pool }

func (p unconfirmedPool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	if err := p.Pool.Publish(ctx, urls, evt); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestClientWriteWithoutConfirmation(t *testing.T) {
	tests := []struct {
		name     string
		content  string
		answer   bool          // the server answers after one second
		closes   time.Duration // when the connection closes, 0 for never
		wantErr  error
		wantWait time.Duration
		want     []string // messages that Read returns
	}{
		{name: "request without a response", content: request, wantErr: errRejected, wantWait: core.Timeout},
		{name: "request with a response", content: request, answer: true, wantWait: time.Second, want: []string{response}},
		{name: "notification", content: notification, wantErr: errRejected, wantWait: core.Timeout},
		{name: "request, then the connection closes", content: request, closes: 2 * time.Second, wantErr: mcp.ErrConnectionClosed, wantWait: 2 * time.Second},
		{name: "notification, then the connection closes", content: notification, closes: 2 * time.Second, wantErr: mcp.ErrConnectionClosed, wantWait: 2 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server := newPeer(t, pool)
				server.serve(t, func(req nostr.Event) []nostr.Event {
					if !tt.answer {
						return nil
					}
					time.Sleep(time.Second)
					return []nostr.Event{server.event(t, req, core.KindMessage, response, eTag(req))}
				})
				conn := connect(t, newTransport(t, testOptions(t, unconfirmedPool{pool}, server.pubKey)))
				if tt.closes > 0 {
					time.AfterFunc(tt.closes, func() { conn.Close() })
				}

				start := time.Now()
				err := conn.Write(t.Context(), decode(t, tt.content))
				if waited := time.Since(start); waited != tt.wantWait {
					t.Errorf("Write returned after %v, want %v", waited, tt.wantWait)
				}
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("Write error = %v, want %v", err, tt.wantErr)
				}
				if tt.closes > 0 {
					return
				}
				time.Sleep(2 * core.Timeout)
				if got := readAll(t, conn); !slices.Equal(got, tt.want) {
					t.Errorf("received %q, want %q", got, tt.want)
				}
			})
		})
	}
}

func TestClientClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		server := newPeer(t, pool)
		conn := connect(t, newTransport(t, testOptions(t, pool, server.pubKey)))
		write(t, conn, request) // never answered

		readErr := make(chan error, 1)
		go func() {
			_, err := conn.Read(context.Background())
			readErr <- err
		}()
		synctest.Wait() // until Read is blocked

		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				if err := conn.Close(); err != nil {
					t.Errorf("Close: %v", err)
				}
			})
		}
		wg.Wait()

		if err := <-readErr; !errors.Is(err, mcp.ErrConnectionClosed) || !errors.Is(err, io.EOF) {
			t.Errorf("Read error = %v, want ErrConnectionClosed and io.EOF", err)
		}
		if err := conn.Write(t.Context(), decode(t, request)); !errors.Is(err, mcp.ErrConnectionClosed) {
			t.Errorf("Write error = %v, want ErrConnectionClosed", err)
		}
	})
}

// Nobody reads here. The reader goroutine must still stop, or synctest fails.
func TestClientCloseWithFullBuffer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		server := newPeer(t, pool)
		server.serve(t, func(req nostr.Event) []nostr.Event {
			var events []nostr.Event
			for i := range 2 * inboundBuffer {
				content := fmt.Sprintf(`{"jsonrpc":"2.0","method":"notifications/message","params":{"data":%d}}`, i)
				events = append(events, server.event(t, req, core.KindMessage, content))
			}
			return events
		})
		conn := connect(t, newTransport(t, testOptions(t, pool, server.pubKey)))
		write(t, conn, request)
		synctest.Wait()
		conn.Close()
	})
}

// When the pool closes, no message can arrive any more.
func TestClientClosesWithPool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		conn := connect(t, newTransport(t, testOptions(t, pool, nostr.Generate().Public())))
		pool.Close()
		if _, err := conn.Read(t.Context()); !errors.Is(err, mcp.ErrConnectionClosed) {
			t.Errorf("Read error = %v, want ErrConnectionClosed", err)
		}
	})
}

func TestClientConnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		server := newPeer(t, pool)
		ctx, cancel := context.WithCancel(t.Context())
		transport := newTransport(t, testOptions(t, pool, server.pubKey))
		conn, err := transport.Connect(ctx)
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		defer conn.Close()

		cancel()
		synctest.Wait()
		write(t, conn, request) // the connection outlives the context of Connect

		if _, err := transport.Connect(t.Context()); err == nil {
			t.Error("a second Connect succeeded")
		}
		if _, err := newTransport(t, testOptions(t, pool, server.pubKey)).Connect(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("Connect with a canceled context: error = %v, want context.Canceled", err)
		}
	})
}

// A real MCP client talks to a fake server that only knows the 2025-11-25 protocol.
func TestClientWithMCPSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		server := newPeer(t, pool)
		var methods []string
		server.serve(t, func(evt nostr.Event) []nostr.Event {
			req, ok := decode(t, evt.Content).(*jsonrpc.Request)
			if !ok {
				t.Errorf("the server received %s, want a request", evt.Content)
				return nil
			}
			methods = append(methods, req.Method)
			resp := &jsonrpc.Response{ID: req.ID}
			switch req.Method {
			case "initialize":
				resp.Result = json.RawMessage(`{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"fake","version":"1"}}`)
			case "tools/call":
				resp.Result = json.RawMessage(`{"content":[{"type":"text","text":"hi"}]}`)
			case "notifications/initialized":
				return nil
			default:
				resp.Error = &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "method not found"}
			}
			content, err := core.EncodeContent(resp)
			if err != nil {
				t.Errorf("EncodeContent: %v", err)
			}
			return []nostr.Event{server.event(t, evt, core.KindMessage, content, eTag(evt))}
		})

		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		session, err := client.Connect(t.Context(), newTransport(t, testOptions(t, pool, server.pubKey)), nil)
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo"})
		if err != nil {
			t.Fatalf("CallTool: %v", err)
		}
		if text, ok := result.Content[0].(*mcp.TextContent); !ok || text.Text != "hi" {
			t.Errorf("the tool returned %+v, want the text hi", result.Content[0])
		}
		if err := session.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		if err := session.Wait(); err != nil {
			t.Errorf("Wait: %v, want a normal end", err)
		}

		synctest.Wait()
		want := []string{"server/discover", "initialize", "notifications/initialized", "tools/call"}
		if !slices.Equal(methods, want) {
			t.Errorf("the server received %v, want %v", methods, want)
		}
	})
}

// Two programs with the same key send the same messages in the same second, for example two runs
// of `cvm-go call`. Both have to get their answer, so the server must not take the messages of
// the second one for copies.
func TestClientsSendTheSame(t *testing.T) {
	call := toolCall(9, "echo", `{"message":"hi"}`)
	tests := []struct {
		name       string
		encryption core.EncryptionMode
		messages   []string // of each program; the last one is the call
	}{
		{name: "plaintext, stateless", encryption: core.EncryptionDisabled, messages: []string{call}},
		{name: "plaintext, with handshake", encryption: core.EncryptionDisabled, messages: []string{initialize, initialized, call}},
		{name: "encrypted, stateless", encryption: core.EncryptionOptional, messages: []string{call}},
		{name: "encrypted, with handshake", encryption: core.EncryptionOptional, messages: []string{initialize, initialized, call}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				serverOpts := serverOptions(t, pool)
				serverOpts.Encryption = core.EncryptionOptional
				_, serverKey := startServer(t, serverOpts)
				opts := testOptions(t, pool, serverKey)
				opts.Encryption = tt.encryption

				var programs []mcp.Connection
				for range 2 {
					conn := connect(t, newTransport(t, opts))
					for _, message := range tt.messages {
						write(t, conn, message)
						synctest.Wait() // until it is answered; the clock stands still
					}
					programs = append(programs, conn)
				}
				for i, conn := range programs {
					got := readAll(t, conn)
					if want := toolResult(9, "hi"); len(got) == 0 || got[len(got)-1] != want {
						t.Errorf("program %d received %q, want %s at the end", i+1, got, want)
					}
				}
			})
		})
	}
}
