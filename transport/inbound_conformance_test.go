package transport

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
)

// Tests of the limits for incoming events, ported from the TypeScript SDK. CONFORMANCE.md lists every
// case.

// padded returns content with as many copies of char in it as fit into size bytes. Content has to have
// a %s where they go.
func padded(content, char string, size int) string {
	room := size - (len(content) - len("%s"))
	return strings.Replace(content, "%s", strings.Repeat(char, room/len(char)), 1)
}

// src/transport/inbound-limits.test.ts: "drops oversized ASCII and UTF-8 payloads before invoking event
// processing"
func TestConformanceInbound_ContentSize(t *testing.T) {
	const (
		ping   = `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"_meta":{"padding":"%s"}}}`
		notice = `{"jsonrpc":"2.0","method":"notifications/message","params":{"data":"%s"}}`
	)
	tests := []struct {
		name string
		char string
		size int
		read bool
	}{
		{name: "small", char: "a", size: 1000, read: true},
		{name: "as large as possible", char: "a", size: core.MaxContentSize, read: true},
		{name: "too large, ASCII", char: "a", size: core.MaxContentSize + 1},
		{name: "too large, but not in characters", char: "€", size: core.MaxContentSize + 100},
	}
	for _, tt := range tests {
		t.Run("server: "+tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server, serverKey := startServer(t, serverOptions(t, pool))
				client := newPeer(t, pool)
				client.send(t, serverKey, padded(ping, tt.char, tt.size))
				if got := client.receive(t); (len(got) == 1) != tt.read {
					t.Errorf("the server sent %d replies, want it to read the request: %v", len(got), tt.read)
				}
				if open := server.openSessions() == 1; open != tt.read {
					t.Errorf("the client has a session: %v, want %v", open, tt.read)
				}
				client.send(t, serverKey, toolCall(2, "echo", `{"message":"safe"}`))
				if got := client.receiveOne(t).Content; got != toolResult(2, "safe") {
					t.Errorf("the next request was answered with %s", got)
				}
			})
		})
		t.Run("client: "+tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				server := newPeer(t, pool)
				opts := testOptions(t, pool, server.pubKey)
				conn := connect(t, newTransport(t, opts))
				clientKey, err := opts.Signer.GetPublicKey(t.Context())
				if err != nil {
					t.Fatalf("GetPublicKey: %v", err)
				}
				content := padded(notice, tt.char, tt.size)
				server.send(t, clientKey, content)
				server.send(t, clientKey, notification)
				want := []string{notification}
				if tt.read {
					want = []string{content, notification}
				}
				if got := readAll(t, conn); !slices.Equal(got, want) {
					t.Errorf("the client read %d messages, want %d", len(got), len(want))
				}
			})
		})
	}

	// We do not even try to decrypt a gift wrap that is too large.
	for _, size := range []int{core.MaxContentSize, core.MaxContentSize + 1} {
		synctest.Test(t, func(t *testing.T) {
			pool := memrelay.New()
			opts := serverOptions(t, pool)
			key := &countingKeyer{Keyer: opts.Signer}
			opts.Signer, opts.Encryption = key, core.EncryptionRequired
			_, serverKey := startServer(t, opts)
			client := newPeer(t, pool)
			publish(t, pool, client.event(t, nostr.Event{PubKey: serverKey}, ephemeral, strings.Repeat("a", size)))
			synctest.Wait()
			if got := key.decrypted.Load() == 1; got != (size == core.MaxContentSize) {
				t.Errorf("the server decrypted a gift wrap of %d bytes: %v", size, got)
			}
		})
	}
}

// slowKeyer decrypts nothing until ready is closed.
type slowKeyer struct {
	nostr.Keyer
	ready chan struct{}
}

func (k *slowKeyer) Decrypt(ctx context.Context, ciphertext string, sender nostr.PubKey) (string, error) {
	select {
	case <-k.ready:
		return k.Keyer.Decrypt(ctx, ciphertext, sender)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// src/core/utils/task-queue.test.ts: "bounds waiting work while preserving concurrency and recovering
// capacity"
//
// While the signer is slow, the server keeps a limited number of messages, and drops the rest.
func TestConformanceInbound_WaitingEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := feedPool{Pool: memrelay.New(), feed: make(chan nostr.Event)}
		opts := serverOptions(t, pool)
		slow := &slowKeyer{Keyer: opts.Signer, ready: make(chan struct{})}
		key := &countingKeyer{Keyer: slow}
		opts.Signer, opts.Encryption = key, core.EncryptionRequired
		_, serverKey := startServer(t, opts)
		client := newPeer(t, pool.Pool)

		sent := 0
		send := func() { // a gift wrap that nobody can open, because we only count how many the server tries
			sent++
			pool.feed <- client.event(t, nostr.Event{PubKey: serverKey}, ephemeral, strconv.Itoa(sent))
			synctest.Wait()
		}
		const extra = 10
		for range 1 + core.MaxWaitingEvents + extra { // the first one is being decrypted, so it does not wait
			send()
		}
		if got := key.decrypted.Load(); got != 1 {
			t.Fatalf("the server handles %d messages at the same time, want 1", got)
		}
		close(slow.ready)
		synctest.Wait()
		if got := key.decrypted.Load(); got != 1+core.MaxWaitingEvents {
			t.Errorf("the server handled %d messages, want %d", got, 1+core.MaxWaitingEvents)
		}
		send()
		if got := key.decrypted.Load(); got != 2+core.MaxWaitingEvents {
			t.Errorf("the server has handled %d messages after another one, want %d", got, 2+core.MaxWaitingEvents)
		}
	})
}
