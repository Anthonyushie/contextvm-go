//go:build integration

package relay

import (
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
)

const (
	relayAddress = "localhost:3334"
	relayURL     = "ws://" + relayAddress
)

func newTestPool(t *testing.T) *NostrPool {
	t.Helper()
	conn, err := net.DialTimeout("tcp", relayAddress, 5*time.Second)
	if err != nil {
		t.Fatalf("no relay is running (start it with `go run .` in ../contextvm-relay): %v", err)
	}
	conn.Close()
	p := NewNostrPool()
	t.Cleanup(func() { p.Close() })
	return p
}

// newTestEvent returns an event from a random key to recipient.
func newTestEvent(t *testing.T, kind nostr.Kind, createdAt nostr.Timestamp, recipient nostr.PubKey, content string) nostr.Event {
	t.Helper()
	evt := nostr.Event{Kind: kind, CreatedAt: createdAt, Content: content, Tags: nostr.Tags{{"p", recipient.Hex()}}}
	if err := evt.Sign(nostr.Generate()); err != nil {
		t.Fatalf("signing event: %v", err)
	}
	return evt
}

func mustPublish(t *testing.T, p *NostrPool, urls []string, evt nostr.Event) {
	t.Helper()
	if err := p.Publish(t.Context(), urls, evt); err != nil {
		t.Fatalf("Publish: %v", err)
	}
}

// expect fails unless want is the next event to arrive within the time limit.
func expect(t *testing.T, events <-chan nostr.Event, want nostr.Event, limit time.Duration) {
	t.Helper()
	select {
	case got, ok := <-events:
		if !ok {
			t.Fatalf("the channel closed before %q arrived", want.Content)
		}
		if got.ID != want.ID {
			t.Fatalf("got event %q, want %q", got.Content, want.Content)
		}
	case <-time.After(limit):
		t.Fatalf("event %q did not arrive within %v", want.Content, limit)
	}
}

func TestNostrPoolDelivers(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	server := nostr.Generate().Public()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	events, err := p.Subscribe(ctx, []string{relayURL}, nostr.Filter{
		Kinds: []nostr.Kind{core.KindMessage},
		Tags:  nostr.TagMap{"p": {server.Hex()}},
		Since: nostr.Now(),
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	evt := newTestEvent(t, core.KindMessage, nostr.Now(), server, "ping")
	mustPublish(t, p, []string{relayURL}, evt)
	expect(t, events, evt, 2*time.Second)

	cancel()
	select {
	case evt, ok := <-events:
		if ok {
			t.Errorf("got another event: %v", evt)
		}
	case <-time.After(2 * time.Second):
		t.Error("the channel stayed open after ctx ended")
	}
}

func TestNostrPoolRecoversLostConnection(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	proxy := newProxy(t)
	server := nostr.Generate().Public()

	// Gift wraps, because the relay stores them.
	events, err := p.Subscribe(t.Context(), []string{proxy.url}, nostr.Filter{
		Kinds: []nostr.Kind{core.KindGiftWrap},
		Tags:  nostr.TagMap{"p": {server.Hex()}},
		Since: nostr.Now() - 600,
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	before := newTestEvent(t, core.KindGiftWrap, nostr.Now()-300, server, "before")
	mustPublish(t, p, []string{relayURL}, before)
	expect(t, events, before, 2*time.Second)

	proxy.setDown(true)
	during := newTestEvent(t, core.KindGiftWrap, nostr.Now()-300, server, "during")
	mustPublish(t, p, []string{relayURL}, during)
	proxy.setDown(false)

	// The relay sends "before" again too. The dedup set must hide it.
	expect(t, events, during, 15*time.Second)
	after := newTestEvent(t, core.KindGiftWrap, nostr.Now(), server, "after")
	mustPublish(t, p, []string{proxy.url}, after)
	expect(t, events, after, 2*time.Second)
}

func TestNostrPoolDoesNotWaitForSilentRelay(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	silent, err := net.Listen("tcp", "127.0.0.1:0") // accepts connections but never answers
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	urls := []string{"ws://" + silent.Addr().String(), relayURL}
	server := nostr.Generate().Public()

	start := time.Now()
	events, err := p.Subscribe(t.Context(), urls, nostr.Filter{
		Kinds: []nostr.Kind{core.KindMessage},
		Tags:  nostr.TagMap{"p": {server.Hex()}},
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if took := time.Since(start); took < 4*time.Second || took > 6*time.Second {
		t.Errorf("Subscribe took %v, want about 5 s", took)
	}

	start = time.Now()
	evt := newTestEvent(t, core.KindMessage, nostr.Now(), server, "ping")
	mustPublish(t, p, urls, evt)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Publish took %v although one relay accepted at once", took)
	}
	expect(t, events, evt, 2*time.Second)
}

func TestNostrPoolPublishFailures(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	dead := []string{"ws://" + unusedAddress(t), "ws://" + unusedAddress(t)}
	recipient := nostr.Generate().Public()
	evt := newTestEvent(t, core.KindMessage, nostr.Now(), recipient, "ping")

	if err := p.Publish(t.Context(), append([]string{relayURL}, dead...), evt); err != nil {
		t.Errorf("one relay accepted the event, but Publish failed: %v", err)
	}

	err := p.Publish(t.Context(), dead, evt)
	if err == nil {
		t.Fatal("Publish succeeded without a relay")
	}
	for _, url := range dead {
		if !strings.Contains(err.Error(), url) {
			t.Errorf("the error does not mention %s: %v", url, err)
		}
	}

	// The relay refuses other ephemeral kinds.
	refused := newTestEvent(t, 20001, nostr.Now(), recipient, "refused")
	if err := p.Publish(t.Context(), []string{relayURL}, refused); err == nil {
		t.Error("Publish succeeded although the relay refused the event")
	}
}

func TestNostrPoolClose(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	events, err := p.Subscribe(t.Context(), []string{relayURL}, nostr.Filter{Kinds: []nostr.Kind{core.KindMessage}, Since: nostr.Now()})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	p.Close()

	timeout := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-events: // other tests may have sent events
		case <-timeout:
			t.Fatal("the channel stayed open after Close")
		}
	}
	evt := newTestEvent(t, core.KindMessage, nostr.Now(), nostr.Generate().Public(), "late")
	if err := p.Publish(t.Context(), []string{relayURL}, evt); err == nil {
		t.Error("Publish worked after Close")
	}
	if _, err := p.Subscribe(t.Context(), []string{relayURL}, nostr.Filter{}); err == nil {
		t.Error("Subscribe worked after Close")
	}
}

// unusedAddress returns a local address that nothing listens on.
func unusedAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

// proxy sits between the pool and the real relay, so that a test can cut the
// connection.
type proxy struct {
	url string

	mu    sync.Mutex
	down  bool
	conns []net.Conn
}

func newProxy(t *testing.T) *proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	x := &proxy{url: "ws://" + listener.Addr().String()}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return // the listener is closed
			}
			x.connect(client)
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		x.setDown(true)
	})
	return x
}

// connect links client to the relay, or hangs up if the proxy is down.
func (x *proxy) connect(client net.Conn) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.down {
		client.Close()
		return
	}
	server, err := net.Dial("tcp", relayAddress)
	if err != nil {
		client.Close()
		return
	}
	x.conns = append(x.conns, client, server)
	go io.Copy(server, client)
	go io.Copy(client, server)
}

// setDown(true) cuts every connection and refuses new ones.
func (x *proxy) setDown(down bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.down = down
	if down {
		for _, conn := range x.conns {
			conn.Close()
		}
		x.conns = nil
	}
}
