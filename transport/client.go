package transport

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
)

// inboundBuffer is how many messages can wait for Read.
const inboundBuffer = 64

// codeRequestTimeout is the code the TypeScript client uses when a request times
// out. We only report it to our own caller and never send it.
const codeRequestTimeout = -32001

var (
	// errReadClosed also matches io.EOF, which the MCP SDK takes as a normal close.
	errReadClosed = fmt.Errorf("%w: %w", mcp.ErrConnectionClosed, io.EOF)

	// errRejected makes the MCP SDK fail only the message we could not send. It
	// recognizes the code -32005. Any other error from Write ends the session.
	errRejected = &jsonrpc.Error{Code: -32005, Message: "message not sent"}
)

// ClientOptions configures a ClientTransport. Signer, Pool, Relays and
// ServerPubKey are required.
type ClientOptions struct {
	Signer       nostr.Keyer         // the client's key; the server knows the client by its public key
	Pool         relay.Pool          // connects to the relays; it stays open when the connection closes
	Relays       []string            // urls to reach the server through; ResolveRelays can find them
	ServerPubKey nostr.PubKey        // the server; messages from anyone else are ignored
	Encryption   core.EncryptionMode // unless disabled, everything we send is encrypted; default core.EncryptionOptional
	GiftWrap     core.GiftWrapMode   // default core.GiftWrapOptional
	Timeout      time.Duration       // how long to try to send a message, and then to wait for its response; default core.Timeout
	Logger       *slog.Logger        // default slog.Default()

	// ServerCapabilities is what the server's announcement says, if you have read it. Without
	// it, we learn what the server supports from its first message. Only EphemeralEncryption
	// is used so far.
	ServerCapabilities core.PeerCapabilities

	// Stateless skips the MCP handshake: the connection answers initialize itself, like the
	// TypeScript SDK. So connecting is faster, but it also succeeds when there is no server,
	// and the MCP session has made-up server info. ServerInfo returns the real info once the
	// server has sent its first message.
	Stateless bool
}

// ClientTransport connects an MCP client to one ContextVM server.
type ClientTransport struct {
	opts ClientOptions
	used atomic.Bool
	conn atomic.Pointer[clientConn] // nil until Connect succeeds
}

var _ mcp.Transport = (*ClientTransport)(nil)

// NewClientTransport checks opts and returns a transport for one connection. It
// does not close opts.Pool, so several transports can share a pool.
func NewClientTransport(opts ClientOptions) (*ClientTransport, error) {
	switch {
	case opts.Signer == nil:
		return nil, errors.New("client transport: Signer is missing")
	case opts.Pool == nil:
		return nil, errors.New("client transport: Pool is missing")
	case len(opts.Relays) == 0:
		return nil, errors.New("client transport: Relays is empty")
	case opts.ServerPubKey == nostr.ZeroPK:
		return nil, errors.New("client transport: ServerPubKey is missing")
	}
	opts.Relays = slices.Clone(opts.Relays)
	if opts.Timeout <= 0 {
		opts.Timeout = core.Timeout
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &ClientTransport{opts: opts}, nil
}

// Connect implements mcp.Transport. It returns once the subscription is live. The
// connection stays open after ctx ends, until it is closed.
func (t *ClientTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	if t.used.Swap(true) {
		return nil, errors.New("connecting: a ClientTransport can only connect once")
	}
	pubKey, err := t.opts.Signer.GetPublicKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("connecting: getting our public key: %w", err)
	}

	connCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel) // until we are connected
	events, err := t.opts.Pool.Subscribe(connCtx, t.opts.Relays, nostr.Filter{
		Kinds: []nostr.Kind{core.KindMessage, core.KindGiftWrap, core.KindEphemeralGiftWrap},
		Tags:  nostr.TagMap{core.TagPubKey: {pubKey.Hex()}},
		Since: nostr.Now(),
	})
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("connecting: %w", err)
	}

	c := &clientConn{
		opts:     t.opts,
		ctx:      connCtx,
		cancel:   cancel,
		inbound:  make(chan jsonrpc.Message, inboundBuffer),
		opener:   newOpener(t.opts.Signer, pubKey, t.opts.Encryption),
		seen:     newMessageLog(core.DedupSize, core.DedupMaxSize),
		pending:  make(map[string]pendingRequest),
		requests: make(map[jsonrpc.ID]string),

		serverCapabilities: t.opts.ServerCapabilities,
	}
	t.conn.Store(c)
	waiting := make(chan nostr.Event, core.MaxWaitingEvents)
	go admit(connCtx, events, waiting, t.opts.Logger) // ends when the connection closes
	go c.readEvents(waiting)
	return c, nil
}

// ServerInfo returns the same as the method of the connection. It is here because an
// mcp.ClientSession does not give access to its connection.
func (t *ClientTransport) ServerInfo() (core.ServerInfo, core.PeerCapabilities) {
	c := t.conn.Load()
	if c == nil {
		return core.ServerInfo{}, t.opts.ServerCapabilities
	}
	return c.ServerInfo()
}

// clientConn is the connection to one server.
type clientConn struct {
	opts    ClientOptions
	ctx     context.Context // ends when the connection closes
	cancel  context.CancelFunc
	inbound chan jsonrpc.Message
	opener  *opener
	seen    *messageLog // messages from the server

	mu                 sync.Mutex
	pending            map[string]pendingRequest // our requests, by event id
	requests           map[jsonrpc.ID]string     // event ids of the server's requests
	capabilitiesSent   bool
	serverInfo         core.ServerInfo
	serverCapabilities core.PeerCapabilities
}

// pendingRequest is a request that has no response yet.
type pendingRequest struct {
	id          jsonrpc.ID
	stopPublish context.CancelFunc
	expiry      *time.Timer // nil until a relay has accepted the request
}

// Read implements mcp.Connection.
func (c *clientConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	select {
	case msg := <-c.inbound:
		return msg, nil
	case <-c.ctx.Done():
		return nil, errReadClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Write implements mcp.Connection. It returns once a relay has accepted msg, and
// gives up after opts.Timeout or when the connection closes.
func (c *clientConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	ctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()

	if c.ctx.Err() != nil {
		return mcp.ErrConnectionClosed
	}
	err := c.send(ctx, msg)
	if err != nil && c.ctx.Err() != nil {
		return mcp.ErrConnectionClosed
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errRejected, err)
	}
	return nil
}

// Close implements mcp.Connection.
func (c *clientConn) Close() error {
	c.cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, request := range c.pending {
		if request.expiry != nil {
			request.expiry.Stop()
		}
	}
	return nil
}

// SessionID implements mcp.Connection. Like the SDK's stdio connection we have no
// session id: the server knows us by our public key.
func (c *clientConn) SessionID() string { return "" }

// ServerInfo returns what the server says about itself, and what it supports. We learn that
// from the tags of its first message. Before, only ClientOptions.ServerCapabilities is known.
func (c *clientConn) ServerInfo() (core.ServerInfo, core.PeerCapabilities) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.serverInfo, c.serverCapabilities
}

func (c *clientConn) send(ctx context.Context, msg jsonrpc.Message) error {
	if c.opts.Stateless {
		if answered, err := c.answerHandshake(ctx, msg); answered {
			return err
		}
	}
	content, err := core.EncodeContent(msg)
	if err != nil {
		return err
	}

	isRequest := core.IsRequest(msg)
	var tags [][]string
	if isRequest {
		tags = c.unsentCapabilityTags()
	}
	if core.IsResponse(msg) {
		requestEvent, ok := c.takeRequest(core.RequestID(msg))
		if !ok {
			return errors.New("the response does not answer a request from the server")
		}
		tags = [][]string{{core.TagEvent, requestEvent}}
	}

	// An event id depends only on our key, the time in seconds, the tags and the content. Another
	// program with our key can send the same message in the same second, and the server would
	// ignore the second event as a duplicate. The nonce gives every event its own id.
	tags = append(tags, []string{core.TagNonce, rand.Text()})

	template := core.NewMessageTemplate(c.opts.ServerPubKey.Hex(), content, tags...)
	evt, err := signer.Sign(ctx, c.opts.Signer, template)
	if err != nil {
		return err
	}
	sealed, err := seal(evt, c.opts.ServerPubKey, c.wrapKind())
	if err != nil {
		return err
	}
	if !isRequest {
		return c.opts.Pool.Publish(ctx, c.opts.Relays, sealed)
	}

	// The response can arrive before a relay confirms the request, and some relays
	// never confirm. So expect the response from now on, and let it end Publish. The
	// response names evt, also when that is inside a gift wrap.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.addPending(evt.ID.Hex(), pendingRequest{id: core.RequestID(msg), stopPublish: cancel})
	if err := c.opts.Pool.Publish(ctx, c.opts.Relays, sealed); err != nil {
		if _, unanswered := c.takePending(evt.ID.Hex()); unanswered {
			return err
		}
	}
	c.requestSent(evt.ID.Hex())
	return nil
}

// readEvents handles incoming events until the connection closes or the subscription ends.
func (c *clientConn) readEvents(events <-chan nostr.Event) {
	defer c.Close() // also when the pool ended the subscription
	for evt := range events {
		if c.ctx.Err() != nil {
			return // nobody reads the events that still wait
		}
		c.handleEvent(evt)
	}
}

// handleEvent passes the message in evt to Read, or drops it. The pool already
// checked the event's id and signature.
func (c *clientConn) handleEvent(evt nostr.Event) {
	log := c.opts.Logger.With("event", evt.ID.Hex())
	in, ok := c.opener.open(c.ctx, evt, log)
	if !ok {
		return
	}
	evt = in.event
	if evt.PubKey != c.opts.ServerPubKey {
		log.Debug("ignored an event that is not from the server", "pubkey", evt.PubKey.Hex())
		return
	}
	if !c.seen.add(evt.ID, evt.CreatedAt) {
		log.Debug("ignored a duplicate event")
		return
	}
	c.learnServerInfo(evt)
	msg, err := core.DecodeContent(evt.Content)
	if err != nil {
		log.Warn("dropped an invalid message", "error", err)
		return
	}

	var answers string // the event id of the request that evt belongs to
	if tag := evt.Tags.Find(core.TagEvent); tag != nil {
		answers = tag[1]
	}
	switch msg := msg.(type) {
	case *jsonrpc.Response:
		id, ok := c.takePending(answers)
		if !ok {
			log.Warn("dropped a response that matches no pending request", "request", answers)
			return
		}
		msg.ID = id // the e tag decides which request this answers, not the id in the message
	case *jsonrpc.Request:
		if msg.ID.IsValid() {
			c.addRequest(msg.ID, evt.ID.Hex())
		} else if answers != "" && !c.isPending(answers) {
			log.Warn("dropped a notification for an unknown request", "request", answers)
			return
		}
	}
	c.deliver(msg)
}

// deliver passes msg to Read, and waits while the buffer is full.
func (c *clientConn) deliver(msg jsonrpc.Message) {
	select {
	case c.inbound <- msg:
	case <-c.ctx.Done():
	}
}

// wrapKind returns the gift wrap kind for our next message, or plaintext.
func (c *clientConn) wrapKind() int {
	if c.opts.Encryption == core.EncryptionDisabled {
		return plaintext
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.opts.GiftWrap.Kind(c.serverCapabilities.EphemeralEncryption, core.KindGiftWrap)
}

// learnServerInfo remembers what the server says in the tags of evt. Normally only its
// first message has such tags.
func (c *clientConn) learnServerInfo(evt nostr.Event) {
	info := core.LearnServerInfo(plainTags(evt))
	capabilities := capabilitiesIn(evt)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.serverInfo == (core.ServerInfo{}) {
		c.serverInfo = info
	}
	c.serverCapabilities = c.serverCapabilities.Merge(capabilities)
}

// unsentCapabilityTags returns our capability tags until a request has carried them.
func (c *clientConn) unsentCapabilityTags() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.capabilitiesSent {
		return nil
	}
	return core.CapabilityTags(c.opts.Encryption, c.opts.GiftWrap)
}

func (c *clientConn) addPending(eventID string, request pendingRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending[eventID] = request
}

// requestSent starts the timeout of a request that has no response yet. If none
// arrives in time, the caller gets an error response instead of waiting forever.
func (c *clientConn) requestSent(eventID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.capabilitiesSent = true
	request, ok := c.pending[eventID]
	if !ok {
		return
	}
	request.expiry = time.AfterFunc(c.opts.Timeout, func() {
		if _, ok := c.takePending(eventID); ok {
			c.deliver(&jsonrpc.Response{ID: request.id, Error: &jsonrpc.Error{
				Code:    codeRequestTimeout,
				Message: fmt.Sprintf("no response from the server within %v", c.opts.Timeout),
			}})
		}
	})
	c.pending[eventID] = request
}

// takePending removes a pending request and returns its JSON-RPC id.
func (c *clientConn) takePending(eventID string) (jsonrpc.ID, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	request, ok := c.pending[eventID]
	if ok {
		request.stopPublish()
		if request.expiry != nil {
			request.expiry.Stop()
		}
		delete(c.pending, eventID)
	}
	return request.id, ok
}

func (c *clientConn) isPending(eventID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.pending[eventID]
	return ok
}

// addRequest remembers which event carried a request from the server.
func (c *clientConn) addRequest(id jsonrpc.ID, eventID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests[id] = eventID
}

// takeRequest removes a request from the server and returns its event id.
func (c *clientConn) takeRequest(id jsonrpc.ID) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	eventID, ok := c.requests[id]
	delete(c.requests, id)
	return eventID, ok
}
