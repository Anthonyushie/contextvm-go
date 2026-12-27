// How the server works.
//
// Goroutines. Server.Run owns all of them and returns only after they ended:
//
//   - The dispatcher is the goroutine that called Run. It alone reads events from the relays, and
//     it alone opens, replaces, evicts and times out sessions. It never waits for a client or for a
//     relay, so a slow client cannot delay the others. It ends when Run's context ends.
//   - One goroutine per session (runSession) connects the client to MCPServer or calls OnSession,
//     and then waits. It ends after the client's connection closed.
//   - One goroutine (sendRefusals) sends the errors that the dispatcher answers by itself. It ends
//     when Run's context ends.
//
// The MCP SDK starts goroutines of its own for each session. They call Read and Write on the
// connection, and end when it closes.
//
// Session lifecycle:
//
//  1. Open. The first request from a public key creates a serverConn. If that request is not
//     initialize, the MCP session starts out initialized (see needsState). Notifications and
//     responses never open a session.
//  2. Use. The dispatcher puts the client's messages in the connection's inbound channel, where Read
//     finds them. Write publishes the answers, and adds the e tag that names the request's event.
//  3. Replace. The MCP SDK accepts initialize only once per session, so another initialize from the
//     same public key opens a new session. The old one gets no more messages, and closes once it has
//     answered the requests it already had.
//  4. Close. A connection closes when the MCP side closes it, when it was idle for IdleTimeout, when
//     a new client needs its place (MaxSessions) or when Run ends. That ends its MCP session. The
//     client's next request opens a new session, as in step 1.

package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// refusalBuffer is how many refusals can wait to be sent. More are dropped.
const refusalBuffer = 64

var errBufferFull = errors.New("too many messages are waiting")

// ServerInfo describes a server to its clients. Empty fields are not sent.
type ServerInfo struct{ Name, About, Website, Picture string }

// ServerOptions configures a Server. Signer, Pool, Relays, and either MCPServer
// or OnSession are required.
type ServerOptions struct {
	Signer    nostr.Keyer
	Pool      relay.Pool
	Relays    []string
	MCPServer *mcp.Server // used when OnSession is nil

	// OnSession is an optional hook (the gateway uses it). It is called once per new client, in its own
	// goroutine, with a Transport whose Connect returns that client's connection. An error closes the
	// connection. ctx ends when the connection closes, and OnSession must then return.
	//
	// stateless means that the client skipped the initialize handshake, so the MCP session has to start
	// out initialized. A client that sends initialize again gets a new session, and a new call.
	OnSession func(ctx context.Context, client nostr.PubKey, t mcp.Transport, stateless bool) error

	Info       ServerInfo
	Encryption core.EncryptionMode // must be core.EncryptionDisabled until encryption is built
	GiftWrap   core.GiftWrapMode
	Allowed    []nostr.PubKey // empty means everyone
	Announced  bool           // public server: answers clients that are not allowed with an error

	MaxSessions int           // when full, the session unused for longest closes; default core.MaxSessions
	IdleTimeout time.Duration // closes a session without messages and open requests; default core.IdleTimeout
	Logger      *slog.Logger  // default slog.Default()
}

// Server serves MCP to many ContextVM clients. Each client, known by its public
// key, gets its own MCP session.
type Server struct {
	opts       ServerOptions
	allowed    map[nostr.PubKey]bool
	commonTags [][]string // sent with the first message to each client
	started    atomic.Bool
	seen       *relay.Dedup
	refusals   chan refusal
	running    sync.WaitGroup // every goroutine that Run started

	mu      sync.Mutex
	conns   map[*serverConn]bool         // every open connection
	current map[nostr.PubKey]*serverConn // the connection that gets a client's messages
}

// refusal is an error response that the dispatcher sends without a session.
type refusal struct {
	client  nostr.PubKey
	eventID string
	id      jsonrpc.ID
	message string
}

// NewServer checks opts and returns a server that is ready to Run. The server
// does not close opts.Pool.
func NewServer(opts ServerOptions) (*Server, error) {
	switch {
	case opts.Signer == nil:
		return nil, errors.New("server: Signer is missing")
	case opts.Pool == nil:
		return nil, errors.New("server: Pool is missing")
	case len(opts.Relays) == 0:
		return nil, errors.New("server: Relays is empty")
	case opts.MCPServer == nil && opts.OnSession == nil:
		return nil, errors.New("server: MCPServer or OnSession is required")
	case opts.Encryption != core.EncryptionDisabled:
		return nil, fmt.Errorf("server: encryption mode %v is not supported yet, use disabled", opts.Encryption)
	}
	opts.Relays = slices.Clone(opts.Relays)
	if opts.MaxSessions <= 0 {
		opts.MaxSessions = core.MaxSessions
	}
	if opts.IdleTimeout <= 0 {
		opts.IdleTimeout = core.IdleTimeout
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	allowed := make(map[nostr.PubKey]bool)
	for _, client := range opts.Allowed {
		allowed[client] = true
	}
	commonTags := core.ServerInfoTags(opts.Info.Name, opts.Info.About, opts.Info.Website, opts.Info.Picture)
	commonTags = append(commonTags, core.CapabilityTags(opts.Encryption, opts.GiftWrap)...)

	return &Server{
		opts:       opts,
		allowed:    allowed,
		commonTags: commonTags,
		seen:       relay.NewDedup(core.DedupSize),
		refusals:   make(chan refusal, refusalBuffer),
		conns:      make(map[*serverConn]bool),
		current:    make(map[nostr.PubKey]*serverConn),
	}, nil
}

// Run serves clients until ctx ends. Then it closes every session, waits until
// their tool calls returned, and returns nil. It can only be called once.
func (s *Server) Run(ctx context.Context) error {
	if s.started.Swap(true) {
		return errors.New("running server: Run can only be called once")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer s.running.Wait()
	defer cancel() // runs before Wait, and closes every connection

	events, err := s.subscribe(ctx)
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("running server: %w", err)
	}
	s.running.Go(func() { s.sendRefusals(ctx) })
	return s.dispatch(ctx, events)
}

// subscribe asks the relays for every event addressed to us from now on.
func (s *Server) subscribe(ctx context.Context) (<-chan nostr.Event, error) {
	pubKey, err := s.opts.Signer.GetPublicKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting our public key: %w", err)
	}
	events, err := s.opts.Pool.Subscribe(ctx, s.opts.Relays, nostr.Filter{
		Kinds: []nostr.Kind{core.KindMessage, core.KindGiftWrap, core.KindEphemeralGiftWrap},
		Tags:  nostr.TagMap{core.TagPubKey: {pubKey.Hex()}},
		Since: nostr.Now(),
	})
	if err != nil {
		return nil, err
	}
	s.opts.Logger.Info("server is listening", "pubkey", pubKey.Hex(), "relays", s.opts.Relays)
	return events, nil
}

// dispatch handles incoming events until ctx or the subscription ends.
func (s *Server) dispatch(ctx context.Context, events <-chan nostr.Event) error {
	idleCheck := time.NewTicker(max(s.opts.IdleTimeout/4, time.Second))
	defer idleCheck.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-idleCheck.C:
			s.closeIdle()
		case evt, ok := <-events:
			if ok {
				s.handleEvent(ctx, evt)
			} else if ctx.Err() == nil {
				return errors.New("running server: the relay subscription ended")
			} else {
				return nil
			}
		}
	}
}

// handleEvent passes the message in evt to its sender's session, or drops it.
func (s *Server) handleEvent(ctx context.Context, evt nostr.Event) {
	log := s.opts.Logger.With("event", evt.ID.Hex(), "client", evt.PubKey.Hex())
	if evt.Kind != core.KindMessage {
		log.Debug("ignored an encrypted event", "kind", int(evt.Kind))
		return
	}
	if !evt.CheckID() || !evt.VerifySignature() {
		log.Warn("dropped an event with a wrong id or signature")
		return
	}
	if !s.seen.Add(evt.ID) {
		log.Debug("ignored a duplicate event")
		return
	}
	msg, err := core.DecodeContent(evt.Content)
	if err != nil {
		log.Warn("dropped an invalid message", "error", err)
		return
	}
	if len(s.allowed) > 0 && !s.allowed[evt.PubKey] {
		log.Warn("dropped a message from a client that is not allowed")
		if s.opts.Announced {
			s.refuse(evt, msg, "Unauthorized")
		}
		return
	}

	conn := s.connection(evt.PubKey)
	if core.IsRequest(msg) && (conn == nil || core.Method(msg) == core.MethodInitialize) {
		conn = s.openSession(ctx, evt.PubKey, needsState(msg))
	}
	if conn == nil {
		log.Debug("ignored a message that belongs to no session")
		return
	}
	if err := conn.deliver(evt.ID.Hex(), msg); err != nil {
		log.Warn("dropped a message", "error", err)
		s.refuse(evt, msg, "Server busy")
	}
}

// connection returns the open connection of client, or nil.
func (s *Server) connection(client nostr.PubKey) *serverConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	conn := s.current[client]
	if conn == nil || conn.closed() {
		return nil
	}
	return conn
}

// openSession starts a new session for client, which replaces the one it has.
func (s *Server) openSession(ctx context.Context, client nostr.PubKey, stateless bool) *serverConn {
	connCtx, cancel := context.WithCancel(ctx)
	conn := &serverConn{
		server:   s,
		client:   client,
		ctx:      connCtx,
		cancel:   cancel,
		inbound:  make(chan jsonrpc.Message, inboundBuffer),
		requests: make(map[jsonrpc.ID]clientRequest),
		lastUsed: time.Now(),
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if previous := s.current[client]; previous != nil {
		previous.retire()
		if previous.closed() {
			s.forget(previous)
		}
	}
	if len(s.conns) >= s.opts.MaxSessions {
		s.evictOldest()
	}
	s.conns[conn] = true
	s.current[client] = conn
	s.running.Go(func() { s.runSession(conn, stateless) })
	return conn
}

// runSession serves one connection until it closes.
func (s *Server) runSession(conn *serverConn, stateless bool) {
	log := s.opts.Logger.With("client", conn.client.Hex())
	log.Debug("session opened", "stateless", stateless)
	defer log.Debug("session closed")
	defer func() {
		conn.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.forget(conn)
	}()

	transport := &sessionTransport{conn: conn}
	if s.opts.OnSession != nil {
		if err := s.opts.OnSession(conn.ctx, conn.client, transport, stateless); err != nil {
			if !conn.closed() {
				log.Error("could not serve a client", "error", err)
			}
			return
		}
		<-conn.ctx.Done()
		return
	}

	var opts *mcp.ServerSessionOptions
	if stateless {
		opts = &mcp.ServerSessionOptions{State: statelessState()}
	}
	session, err := s.opts.MCPServer.Connect(conn.ctx, transport, opts)
	if err != nil {
		log.Error("could not serve a client", "error", err)
		return
	}
	session.Wait() // its error only says that the connection closed
}

// forget removes conn. The caller holds s.mu.
func (s *Server) forget(conn *serverConn) {
	delete(s.conns, conn)
	if s.current[conn.client] == conn {
		delete(s.current, conn.client)
	}
}

// evictOldest closes the connection that was unused for longest. The caller holds s.mu.
func (s *Server) evictOldest() {
	var oldest *serverConn
	for conn := range s.conns {
		if oldest == nil || conn.idleSince().Before(oldest.idleSince()) {
			oldest = conn
		}
	}
	s.opts.Logger.Info("closing the oldest session to make room", "client", oldest.client.Hex())
	oldest.Close()
	s.forget(oldest)
}

// closeIdle closes the connections that were idle for too long.
func (s *Server) closeIdle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.conns {
		if !conn.busy() && time.Since(conn.idleSince()) >= s.opts.IdleTimeout {
			s.opts.Logger.Debug("closing an idle session", "client", conn.client.Hex())
			conn.Close()
			s.forget(conn)
		}
	}
}

// refuse answers msg with an error, if it is a request. It never waits.
func (s *Server) refuse(evt nostr.Event, msg jsonrpc.Message, message string) {
	if !core.IsRequest(msg) {
		return
	}
	select {
	case s.refusals <- refusal{client: evt.PubKey, eventID: evt.ID.Hex(), id: core.RequestID(msg), message: message}:
	default:
		s.opts.Logger.Warn("too many refusals are waiting, dropped one", "client", evt.PubKey.Hex())
	}
}

// sendRefusals sends what refuse collected until ctx ends.
func (s *Server) sendRefusals(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-s.refusals:
			msg := &jsonrpc.Response{ID: r.id, Error: &jsonrpc.Error{Code: core.CodeServerError, Message: r.message}}
			sendCtx, cancel := context.WithTimeout(ctx, core.Timeout)
			err := s.publish(sendCtx, r.client, msg, []string{core.TagEvent, r.eventID})
			cancel()
			if err != nil {
				s.opts.Logger.Warn("could not refuse a request", "client", r.client.Hex(), "error", err)
			}
		}
	}
}

// publish signs msg and sends it to client.
func (s *Server) publish(ctx context.Context, client nostr.PubKey, msg jsonrpc.Message, tags ...[]string) error {
	content, err := core.EncodeContent(msg)
	if err != nil {
		return err
	}
	evt, err := signer.Sign(ctx, s.opts.Signer, core.NewMessageTemplate(client.Hex(), content, tags...))
	if err != nil {
		return err
	}
	return s.opts.Pool.Publish(ctx, s.opts.Relays, evt)
}

// needsState reports whether a session that begins with request must start out
// initialized, because no handshake will follow. A request of MCP 2026-07-28 or
// later does not need that: it names its protocol version itself, in _meta.
func needsState(request jsonrpc.Message) bool {
	if core.Method(request) == core.MethodInitialize {
		return false
	}
	var params struct {
		Meta map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(request.(*jsonrpc.Request).Params, &params); err != nil {
		return true
	}
	_, ok := params.Meta[mcp.MetaKeyProtocolVersion]
	return !ok
}

// statelessState is what the handshake would have left behind.
func statelessState() *mcp.ServerSessionState {
	return &mcp.ServerSessionState{
		InitializeParams: &mcp.InitializeParams{
			ProtocolVersion: core.StatelessProtocolVersion,
			ClientInfo:      &mcp.Implementation{Name: "stateless client", Version: "unknown"},
			Capabilities:    &mcp.ClientCapabilities{},
		},
		InitializedParams:         &mcp.InitializedParams{},
		NegotiatedProtocolVersion: core.StatelessProtocolVersion,
	}
}

// sessionTransport hands out the connection of one client, once.
type sessionTransport struct {
	conn *serverConn
	used atomic.Bool
}

// Connect implements mcp.Transport.
func (t *sessionTransport) Connect(context.Context) (mcp.Connection, error) {
	if t.used.Swap(true) {
		return nil, errors.New("connecting: a session's transport can only connect once")
	}
	return t.conn, nil
}

// serverConn is the connection to one client.
type serverConn struct {
	server  *Server
	client  nostr.PubKey
	ctx     context.Context // ends when the connection closes
	cancel  context.CancelFunc
	inbound chan jsonrpc.Message

	mu             sync.Mutex
	requests       map[jsonrpc.ID]clientRequest // without a response yet, by the id that the MCP side sees
	lastUsed       time.Time
	commonTagsSent bool
	retired        bool // closes once requests is empty
}

// clientRequest is a request from the client that has no response yet.
type clientRequest struct {
	eventID string
	id      jsonrpc.ID // the client's own id
}

// Read implements mcp.Connection.
func (c *serverConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	select {
	case msg := <-c.inbound:
		return msg, nil
	case <-c.ctx.Done():
		return nil, errReadClosed
	case <-ctx.Done():
		if c.closed() {
			return nil, errReadClosed
		}
		return nil, ctx.Err()
	}
}

// Write implements mcp.Connection. It returns once a relay has accepted msg, and
// gives up after core.Timeout or when the connection closes.
func (c *serverConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	if c.closed() {
		return mcp.ErrConnectionClosed
	}
	ctx, cancel := context.WithTimeout(ctx, core.Timeout)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()

	tags := c.unsentCommonTags()
	if response, ok := msg.(*jsonrpc.Response); ok {
		request, ok := c.request(response.ID)
		if !ok {
			return nil // the client cancelled the request, so it gets no response
		}
		defer c.finishRequest(response.ID)
		answer := *response
		answer.ID = request.id
		msg = &answer
		tags = append([][]string{{core.TagEvent, request.eventID}}, tags...)
	}

	err := c.server.publish(ctx, c.client, msg, tags...)
	if err != nil && c.closed() {
		return mcp.ErrConnectionClosed
	}
	if err != nil {
		c.server.opts.Logger.Warn("could not send a message", "client", c.client.Hex(), "error", err)
		return fmt.Errorf("%w: %w", errRejected, err)
	}
	c.messageSent()
	return nil
}

// Close implements mcp.Connection.
func (c *serverConn) Close() error {
	c.cancel()
	return nil
}

// SessionID implements mcp.Connection. It is the client's public key in hex, so a
// tool can see who calls it with request.Session.ID().
func (c *serverConn) SessionID() string { return c.client.Hex() }

func (c *serverConn) closed() bool { return c.ctx.Err() != nil }

// deliver passes a message from the client to Read. It never waits: when the
// buffer is full it returns an error.
func (c *serverConn) deliver(eventID string, msg jsonrpc.Message) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastUsed = time.Now()

	id := core.RequestID(msg)
	if core.IsRequest(msg) {
		// Two programs that share a key can use the same id at the same time. The MCP SDK would
		// reject the second request, so that one gets its event id instead.
		if _, taken := c.requests[id]; taken {
			unique, err := jsonrpc.MakeID(eventID)
			if err != nil {
				return fmt.Errorf("replacing a request id: %w", err)
			}
			request := *msg.(*jsonrpc.Request)
			request.ID = unique
			msg = &request
		}
		c.requests[core.RequestID(msg)] = clientRequest{eventID: eventID, id: id}
	}

	select {
	case c.inbound <- msg:
	default:
		if core.IsRequest(msg) {
			delete(c.requests, core.RequestID(msg))
		}
		return errBufferFull
	}
	if core.Method(msg) == core.MethodCancelled {
		delete(c.requests, cancelledID(msg))
	}
	return nil
}

// cancelledID returns the id of the request that a notifications/cancelled names.
func cancelledID(notification jsonrpc.Message) jsonrpc.ID {
	var params struct {
		RequestID any `json:"requestId"`
	}
	if err := json.Unmarshal(notification.(*jsonrpc.Request).Params, &params); err != nil {
		return jsonrpc.ID{}
	}
	id, err := jsonrpc.MakeID(params.RequestID)
	if err != nil {
		return jsonrpc.ID{}
	}
	return id
}

func (c *serverConn) request(id jsonrpc.ID) (clientRequest, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	request, ok := c.requests[id]
	return request, ok
}

// finishRequest forgets a request that got its response.
func (c *serverConn) finishRequest(id jsonrpc.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.requests, id)
	if c.retired && len(c.requests) == 0 {
		c.cancel()
	}
}

// retire closes the connection as soon as every request has its response.
func (c *serverConn) retire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retired = true
	if len(c.requests) == 0 {
		c.cancel()
	}
}

// unsentCommonTags returns the common tags until a message has carried them.
func (c *serverConn) unsentCommonTags() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.commonTagsSent {
		return nil
	}
	return c.server.commonTags
}

func (c *serverConn) messageSent() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.commonTagsSent = true
	c.lastUsed = time.Now()
}

func (c *serverConn) busy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests) > 0
}

func (c *serverConn) idleSince() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastUsed
}
