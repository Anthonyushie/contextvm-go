package relay

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"fiatjaf.com/nostr"
)

// What a fakeRelay can do with an event. Any other answer refuses the event and is
// the reason.
const (
	accept = "accept"
	ignore = "ignore"  // never answer
	hangUp = "hang up" // close the connection
)

// fakeRelay is a relay in memory. A pool from newFakePool connects to it without
// using the network, so tests can run in a synctest bubble with its fake clock. It
// stores every event, whatever its kind.
type fakeRelay struct {
	url string // set by newFakePool

	mu       sync.Mutex
	down     bool     // refuse connections
	silent   bool     // read messages but never answer
	answers  []string // for the first events; after that, accept
	conns    []*fakeConn
	stored   []nostr.Event
	dials    int            // connections made
	received int            // events received
	requests []nostr.Filter // subscriptions received, without the pool's own checks
}

// fakeConn is the relay's side of one WebSocket connection.
type fakeConn struct {
	net.Conn
	out  chan []byte             // frames to send, so that sending does not stop reading
	subs map[string]nostr.Filter // by subscription id
}

// newFakePool returns a pool that can reach relays and nothing else.
func newFakePool(t *testing.T, relays ...*fakeRelay) *NostrPool {
	t.Helper()
	byAddress := make(map[string]*fakeRelay)
	for i, r := range relays {
		host := fmt.Sprintf("relay%d.test", i)
		r.url = "ws://" + host
		byAddress[host+":80"] = r
	}
	p := NewNostrPool()
	p.client = &http.Client{Transport: &http.Transport{
		DialContext: func(_ context.Context, _, address string) (net.Conn, error) {
			return byAddress[address].dial()
		},
	}}
	t.Cleanup(func() { p.Close() })
	return p
}

func (r *fakeRelay) dial() (net.Conn, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.down {
		return nil, errors.New("connection refused")
	}
	r.dials++
	client, server := net.Pipe()
	conn := &fakeConn{Conn: server, out: make(chan []byte, 100), subs: make(map[string]nostr.Filter)}
	r.conns = append(r.conns, conn)
	go r.serve(conn)
	return client, nil
}

// setDown(true) closes every connection and refuses new ones.
func (r *fakeRelay) setDown(down bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.down = down
	if down {
		for _, conn := range r.conns {
			conn.Close()
		}
		r.conns = nil
	}
}

func (r *fakeRelay) setSilent(silent bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.silent = silent
}

func (r *fakeRelay) dialCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dials
}

func (r *fakeRelay) receivedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.received
}

// lastRequest returns the filter of the latest subscription.
func (r *fakeRelay) lastRequest() nostr.Filter {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests[len(r.requests)-1]
}

func (r *fakeRelay) openSubscriptions() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, conn := range r.conns {
		count += len(conn.subs)
	}
	return count
}

// send delivers evt to the subscriptions that match it, without checking it.
func (r *fakeRelay) send(evt nostr.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.broadcast(evt)
}

// broadcast is send for callers that hold r.mu.
func (r *fakeRelay) broadcast(evt nostr.Event) {
	for _, conn := range r.conns {
		for id, filter := range conn.subs {
			if filter.Matches(evt) {
				conn.send(nostr.EventEnvelope{SubscriptionID: &id, Event: evt})
			}
		}
	}
}

// serve answers the messages on conn until it closes.
func (r *fakeRelay) serve(conn *fakeConn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	if err := acceptWebSocket(conn, reader); err != nil {
		return
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case frame := <-conn.out:
				conn.Write(frame)
			case <-done:
				return
			}
		}
	}()

	for {
		opcode, payload, err := readFrame(reader)
		if err != nil {
			return
		}
		switch opcode {
		case opText:
			message, err := nostr.ParseMessage(string(payload))
			if err != nil {
				return
			}
			r.handle(conn, message)
		case opPing:
			conn.out <- newFrame(opPong, payload)
		case opClose:
			conn.Write(newFrame(opClose, payload))
			return
		}
	}
}

func (r *fakeRelay) handle(conn *fakeConn, message nostr.Envelope) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch message := message.(type) {
	case *nostr.EventEnvelope:
		answer := accept
		if r.received < len(r.answers) {
			answer = r.answers[r.received]
		}
		r.received++
		switch {
		case r.silent || answer == ignore:
		case answer == hangUp:
			conn.Close()
		case answer == accept:
			r.stored = append(r.stored, message.Event)
			r.broadcast(message.Event)
			conn.send(nostr.OKEnvelope{EventID: message.Event.ID, OK: true})
		default:
			conn.send(nostr.OKEnvelope{EventID: message.Event.ID, Reason: answer})
		}
	case *nostr.ReqEnvelope:
		filter := message.Filters[0]
		if !filter.LimitZero {
			r.requests = append(r.requests, filter)
		}
		if r.silent {
			return
		}
		for _, evt := range r.stored {
			if filter.Matches(evt) {
				conn.send(nostr.EventEnvelope{SubscriptionID: &message.SubscriptionID, Event: evt})
			}
		}
		conn.send(nostr.EOSEEnvelope{SubscriptionID: message.SubscriptionID})
		conn.subs[message.SubscriptionID] = filter
	case *nostr.CloseEnvelope:
		delete(conn.subs, string(*message))
	}
}

func (c *fakeConn) send(message json.Marshaler) {
	data, err := message.MarshalJSON()
	if err != nil {
		panic(err)
	}
	c.out <- newFrame(opText, data)
}

// The parts of the WebSocket protocol (RFC 6455) that the pool uses.
const (
	opText  = 1
	opClose = 8
	opPing  = 9
	opPong  = 10
)

func acceptWebSocket(conn net.Conn, reader *bufio.Reader) error {
	req, err := http.ReadRequest(reader)
	if err != nil {
		return err
	}
	hash := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	_, err = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
		base64.StdEncoding.EncodeToString(hash[:]))
	return err
}

// readFrame reads a frame from the client. Clients mask every payload.
func readFrame(reader io.Reader) (opcode byte, payload []byte, err error) {
	var head [2]byte
	if _, err := io.ReadFull(reader, head[:]); err != nil {
		return 0, nil, err
	}
	length := uint64(head[1] & 0x7f)
	switch length {
	case 126:
		var short uint16
		err = binary.Read(reader, binary.BigEndian, &short)
		length = uint64(short)
	case 127:
		err = binary.Read(reader, binary.BigEndian, &length)
	}
	if err != nil {
		return 0, nil, err
	}
	data := make([]byte, 4+length)
	if _, err := io.ReadFull(reader, data); err != nil {
		return 0, nil, err
	}
	mask, payload := data[:4], data[4:]
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
	return head[0] & 0x0f, payload, nil
}

func newFrame(opcode byte, payload []byte) []byte {
	frame := []byte{0x80 | opcode}
	switch {
	case len(payload) < 126:
		frame = append(frame, byte(len(payload)))
	case len(payload) <= 0xffff:
		frame = binary.BigEndian.AppendUint16(append(frame, 126), uint16(len(payload)))
	default:
		frame = binary.BigEndian.AppendUint64(append(frame, 127), uint64(len(payload)))
	}
	return append(frame, payload...)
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

func mustSubscribe(t *testing.T, ctx context.Context, p *NostrPool, urls []string, f nostr.Filter) <-chan nostr.Event {
	t.Helper()
	events, err := p.Subscribe(ctx, urls, f)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	return events
}

// expect fails unless want is the next event to arrive within the time limit.
func expect(t *testing.T, events <-chan nostr.Event, want nostr.Event, limit time.Duration) {
	t.Helper()
	select {
	case got, ok := <-events:
		if !ok {
			t.Fatalf("the channel closed before %q arrived", want.Content)
		}
		if got.ID != want.ID || got.Content != want.Content {
			t.Fatalf("got event %q, want %q", got.Content, want.Content)
		}
	case <-time.After(limit):
		t.Fatalf("event %q did not arrive within %v", want.Content, limit)
	}
}

// expectNone fails if an event arrives within d.
func expectNone(t *testing.T, events <-chan nostr.Event, d time.Duration) {
	t.Helper()
	select {
	case got, ok := <-events:
		if ok {
			t.Fatalf("got event %q, want none", got.Content)
		}
	case <-time.After(d):
	}
}

// expectClosed fails unless events closes within one second.
func expectClosed(t *testing.T, events <-chan nostr.Event) {
	t.Helper()
	timeout := time.After(time.Second)
	for {
		select {
		case _, open := <-events:
			if !open {
				return
			}
		case <-timeout:
			t.Fatal("the channel stayed open")
		}
	}
}
