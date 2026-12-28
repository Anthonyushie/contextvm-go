// How the server works.
//
// Goroutines. Server.Run owns all of them. When it stops, it waits until they ended, but no longer
// than core.ShutdownTimeout: Go cannot stop a tool call that ignores its context.
//
//   - The dispatcher is the goroutine that called Run. It alone handles the events from the relays,
//     and it alone opens, replaces, evicts and times out sessions. It never waits for a client or for
//     a relay, so a slow client cannot delay the others. It does wait for the signer to decrypt a gift
//     wrap: that is quick with a local key, but a bunker (NIP-46) answers over a relay. It ends when
//     Run's context ends.
//   - One goroutine (admit) takes the events from the relays and keeps them until the dispatcher is
//     ready. It drops events that are too large or too many. It ends when Run's context ends.
//   - One goroutine per session (runSession) connects the client to MCPServer or calls OnSession,
//     and then waits. It ends after the client's connection closed.
//   - One goroutine (sendRefusals) sends the errors that the dispatcher answers by itself. It ends
//     when Run's context ends.
//   - One goroutine (publishMetadata) publishes the relay list and the profile. It ends when a relay
//     has them, or when Run's context ends.
//   - On an announced server, one goroutine (announce) publishes the announcements. It then waits
//     until Run's context ends, deletes them, and ends.
//
// The MCP SDK starts goroutines of its own for each session. They call Read and Write on the
// connection, and end when it closes.
//
// Session lifecycle:
//
//  1. Open. The first request from a public key creates a serverConn. If the client skipped the
//     handshake that its MCP version requires, the MCP session starts out initialized (see
//     needsState). Notifications and responses never open a session.
//  2. Use. The dispatcher puts the client's messages in the connection's inbound channel, where Read
//     finds them. Write publishes the messages of the MCP side. Its responses, and the progress of a
//     request, carry an e tag with the id of the request's event. The client answers our own requests
//     the same way, so its e tag tells which connection and which request a response is for. An
//     encrypted request gets an encrypted response, and a plaintext request a plaintext one. Messages
//     that belong to no request take the form of the client's latest message.
//  3. Replace. The MCP SDK accepts initialize only once per session, so another initialize from the
//     same public key opens a new session. The old one gets no more requests, and closes once it has
//     tried to answer those it already had. If the server is full, it closes before that.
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
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/discovery"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
)

const (
	// refusalBuffer is how many refusals can wait to be sent. More are dropped.
	refusalBuffer = 64

	// deleteTimeout limits how long a stopping server waits for its relays to delete the
	// announcements. It is shorter than core.ShutdownTimeout, so that Run does not take a
	// relay that does not answer for a session that is still busy.
	deleteTimeout = core.ShutdownTimeout - time.Second
)

var errBufferFull = errors.New("too many messages are waiting")

// ServerInfo describes a server to its clients. Empty fields are not sent.
type ServerInfo = core.ServerInfo

// ServerOptions configures a Server. Signer, Pool, Relays, and either MCPServer
// or OnSession are required.
type ServerOptions struct {
	Signer    nostr.Keyer // the server's key; clients know the server by its public key
	Pool      relay.Pool  // connects to the relays; it stays open when Run returns
	Relays    []string    // urls of the relays to listen on and answer through
	MCPServer *mcp.Server // serves the clients when OnSession is nil, and is what Announced announces

	// Upstream tells Announced what to announce when MCPServer is nil, because OnSession serves the
	// clients. It leads to a new session with the MCP server. Run calls it once, and closes the session
	// when it has what it needs. If the transport starts a process, that has to end when ctx ends.
	Upstream func(ctx context.Context) mcp.Transport

	// OnSession is an optional hook (the gateway uses it). It is called once per new client, in its own
	// goroutine, with a Transport whose Connect returns that client's connection. An error closes the
	// connection. ctx ends when the connection closes, and OnSession must then return.
	//
	// stateless means that the client skipped the handshake that its MCP version requires, so the MCP
	// session has to start out initialized. It is false for a client of MCP 2026-07-28, which has no
	// handshake. A client that sends initialize again gets a new session, and a new call.
	OnSession func(ctx context.Context, client nostr.PubKey, t mcp.Transport, stateless bool) error

	Info       ServerInfo          // sent with the first message to each client, and announced
	Encryption core.EncryptionMode // which messages we accept; default core.EncryptionOptional
	GiftWrap   core.GiftWrapMode   // default core.GiftWrapOptional
	Allowed    []nostr.PubKey      // empty means everyone

	// Announced makes this a public server. Run publishes what MCPServer or Upstream offers (CEP-6),
	// and deletes that again before it returns, so Signer and Pool have to work until then. Clients that
	// are not allowed get an error instead of no answer.
	Announced bool

	// Run publishes Relays as the server's relay list (CEP-17), even if the server is not announced.
	// Clients that know only the public key find the server with it. NoRelayList turns that off.
	NoRelayList bool

	// Bootstrap are relays where clients look for servers whose relays they do not know. They also get
	// the relay list, the profile and the announcements, but the relay list does not name them, and the
	// server receives nothing there.
	Bootstrap []string

	// Profile is what Nostr apps show about the server (CEP-23), for example "name", "about", "picture"
	// and "lud16" (a Lightning address). Run publishes it, unless it is empty. It replaces the whole
	// profile that the key has.
	Profile map[string]any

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
	opener     *opener     // set by Run
	seen       *messageLog // messages from clients
	refusals   chan refusal
	running    sync.WaitGroup // every goroutine that Run started

	mu      sync.Mutex
	conns   map[*serverConn]bool         // every open connection
	current map[nostr.PubKey]*serverConn // the connection that gets a client's messages
}

// refusal is an error response that the dispatcher sends without a session.
type refusal struct {
	to      received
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
	}
	opts.Relays = slices.Clone(opts.Relays)
	opts.Bootstrap = slices.Clone(opts.Bootstrap)
	opts.Profile = maps.Clone(opts.Profile)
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

	return &Server{
		opts:       opts,
		allowed:    allowed,
		commonTags: core.CommonTags(opts.Info, opts.Encryption, opts.GiftWrap),
		seen:       newMessageLog(core.DedupSize, core.DedupMaxSize),
		refusals:   make(chan refusal, refusalBuffer),
		conns:      make(map[*serverConn]bool),
		current:    make(map[nostr.PubKey]*serverConn),
	}, nil
}

// Run serves clients until ctx ends. Then it closes every session, waits until
// their tool calls returned, and returns nil. If that takes longer than
// core.ShutdownTimeout, it returns an error and leaves those tool calls running.
// Meanwhile, an announced server deletes its announcements. Run can only be called once.
func (s *Server) Run(ctx context.Context) error {
	if s.started.Swap(true) {
		return errors.New("running server: Run can only be called once")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	err := s.serve(ctx)
	cancel() // closes every connection
	if !s.wait(core.ShutdownTimeout) {
		return errors.Join(err, fmt.Errorf("running server: a session is still busy %v after it was closed", core.ShutdownTimeout))
	}
	return err
}

// wait waits until every goroutine that Run started has ended. It returns false
// if that takes longer than limit.
func (s *Server) wait(limit time.Duration) bool {
	ended := make(chan struct{})
	go func() { // ends with the last of those goroutines, which can be after limit
		s.running.Wait()
		close(ended)
	}()
	select {
	case <-ended:
		return true
	case <-time.After(limit):
		return false
	}
}

// serve handles events until ctx or the subscription ends.
func (s *Server) serve(ctx context.Context) error {
	events, err := s.subscribe(ctx)
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("running server: %w", err)
	}
	s.running.Go(func() { s.sendRefusals(ctx) })
	s.running.Go(func() { s.publishMetadata(ctx) })
	if s.opts.Announced {
		s.running.Go(func() { s.announce(ctx) })
	}
	waiting := make(chan nostr.Event, core.MaxWaitingEvents)
	s.running.Go(func() { admit(ctx, events, waiting, s.opts.Logger) })
	return s.dispatch(ctx, waiting)
}

// publishMetadata publishes the server's relay list and profile. They stay on the relays when the
// server stops, because they are still true when it starts again.
func (s *Server) publishMetadata(ctx context.Context) {
	opts := s.opts
	if !opts.NoRelayList {
		err := discovery.PublishRelayList(ctx, opts.Signer, opts.Pool, opts.Relays, opts.Bootstrap)
		if err != nil && ctx.Err() == nil {
			opts.Logger.Error("could not publish the relay list", "error", err)
		}
	}
	if len(opts.Profile) > 0 {
		err := discovery.PublishProfile(ctx, opts.Signer, opts.Pool, opts.Relays, opts.Bootstrap, core.ServerInfo{}, opts.Profile)
		if err != nil && ctx.Err() == nil {
			opts.Logger.Error("could not publish the profile", "error", err)
		}
	}
}

// announce publishes what the server offers. When ctx ends, it deletes that again.
func (s *Server) announce(ctx context.Context) {
	log := s.opts.Logger
	if s.opts.MCPServer == nil && s.opts.Upstream == nil {
		log.Warn("the server is not announced, because MCPServer and Upstream are missing")
		return
	}
	announcer := &discovery.Announcer{
		Signer:     s.opts.Signer,
		Pool:       s.opts.Pool,
		Relays:     s.opts.Relays,
		Bootstrap:  s.opts.Bootstrap,
		Server:     s.opts.MCPServer,
		Upstream:   s.opts.Upstream,
		Info:       s.opts.Info,
		Encryption: s.opts.Encryption,
		GiftWrap:   s.opts.GiftWrap,
	}
	if err := announcer.Publish(ctx); err == nil {
		log.Info("server is announced")
	} else if ctx.Err() == nil {
		log.Error("could not announce the server", "error", err)
	}

	<-ctx.Done()
	deleting, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteTimeout)
	defer cancel()
	if err := announcer.Delete(deleting, "Service offline"); err != nil {
		log.Warn("could not delete the announcements", "error", err)
	}
}

// subscribe asks the relays for every event addressed to us from now on.
func (s *Server) subscribe(ctx context.Context) (<-chan nostr.Event, error) {
	pubKey, err := s.opts.Signer.GetPublicKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting our public key: %w", err)
	}
	s.opener = newOpener(s.opts.Signer, pubKey, s.opts.Encryption)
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
	log := s.opts.Logger.With("event", evt.ID.Hex(), "pubkey", evt.PubKey.Hex())
	if !evt.CheckID() || !evt.VerifySignature() {
		log.Warn("dropped an event with a wrong id or signature")
		return
	}
	in, ok := s.opener.open(ctx, evt, log)
	if !ok {
		return
	}
	evt = in.event
	log = s.opts.Logger.With("event", evt.ID.Hex(), "client", evt.PubKey.Hex())
	if !s.seen.add(evt.ID, evt.CreatedAt) {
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
			s.refuse(in, msg, "Unauthorized")
		}
		return
	}

	if response, ok := msg.(*jsonrpc.Response); ok {
		s.handleResponse(in, response)
		return
	}
	conn := s.connection(evt.PubKey)
	if core.IsRequest(msg) && (conn == nil || core.Method(msg) == core.MethodInitialize) {
		conn = s.openSession(ctx, in, needsState(msg))
	}
	if conn == nil {
		log.Debug("ignored a message that belongs to no session")
		return
	}
	if err := conn.deliver(in, msg); err != nil {
		log.Warn("dropped a message", "error", err)
		s.refuse(in, msg, "Server busy")
	}
}

// handleResponse passes the client's response to the connection that sent the
// request. That can be an old connection, which a new one has replaced.
func (s *Server) handleResponse(in received, response *jsonrpc.Response) {
	evt := in.event
	log := s.opts.Logger.With("event", evt.ID.Hex(), "client", evt.PubKey.Hex())
	var answers string // the event id of our request
	if tag := evt.Tags.Find(core.TagEvent); tag != nil {
		answers = tag[1]
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.conns {
		if conn.client != evt.PubKey {
			continue
		}
		id, ok := conn.takePending(answers)
		if !ok {
			continue
		}
		response.ID = id // the e tag decides which request this answers, not the id in the message
		if err := conn.deliver(in, response); err != nil {
			log.Warn("dropped a message", "error", err)
		}
		return
	}
	log.Warn("dropped a response that matches no pending request", "request", answers)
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

// openSession starts a new session for the client that sent first, which replaces the
// one it has.
func (s *Server) openSession(ctx context.Context, first received, stateless bool) *serverConn {
	client := first.event.PubKey
	connCtx, cancel := context.WithCancel(ctx)
	conn := &serverConn{
		server:   s,
		client:   client,
		ctx:      connCtx,
		cancel:   cancel,
		inbound:  make(chan jsonrpc.Message, inboundBuffer),
		requests: make(map[jsonrpc.ID]*clientRequest),
		pending:  make(map[string]pendingRequest),
		lastUsed: time.Now(),

		// Known from the start, because the MCP side may write before it reads.
		wrapKind:        first.wrapKind,
		clientEphemeral: capabilitiesIn(first.event).EphemeralEncryption,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if previous := s.current[client]; previous != nil {
		previous.retire()
		if previous.closed() {
			s.forget(previous)
		}
	}
	s.current[client] = conn
	if len(s.conns) >= s.opts.MaxSessions {
		s.evictOldest()
	}
	s.conns[conn] = true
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

// evictOldest closes the connection that was unused for longest. Those that a new connection has
// replaced go first, so a client that repeats its handshake cannot end the session of another client.
// The caller holds s.mu.
func (s *Server) evictOldest() {
	replaced := func(conn *serverConn) bool { return s.current[conn.client] != conn }
	var oldest *serverConn
	for conn := range s.conns {
		switch {
		case oldest == nil, replaced(conn) && !replaced(oldest):
			oldest = conn
		case replaced(conn) == replaced(oldest) && conn.idleSince().Before(oldest.idleSince()):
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
func (s *Server) refuse(in received, msg jsonrpc.Message, message string) {
	if !core.IsRequest(msg) {
		return
	}
	select {
	case s.refusals <- refusal{to: in, id: core.RequestID(msg), message: message}:
	default:
		s.opts.Logger.Warn("too many refusals are waiting, dropped one", "client", in.event.PubKey.Hex())
	}
}

// sendRefusals sends what refuse collected until ctx ends.
func (s *Server) sendRefusals(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-s.refusals:
			client := r.to.event.PubKey
			msg := &jsonrpc.Response{ID: r.id, Error: &jsonrpc.Error{Code: core.CodeServerError, Message: r.message}}
			wrapKind := s.replyKind(r.to.wrapKind, false)
			sendCtx, cancel := context.WithTimeout(ctx, core.Timeout)
			err := s.publish(sendCtx, client, wrapKind, msg, []string{core.TagEvent, r.to.event.ID.Hex()})
			cancel()
			if err != nil {
				s.opts.Logger.Warn("could not refuse a request", "client", client.Hex(), "error", err)
			}
		}
	}
}

// replyKind returns the gift wrap kind that answers a message with this wrap kind. The
// answer to a plaintext message is plaintext.
func (s *Server) replyKind(wrapKind int, clientSupportsEphemeral bool) int {
	if wrapKind == plaintext {
		return plaintext
	}
	return s.opts.GiftWrap.Kind(clientSupportsEphemeral, wrapKind)
}

// sign returns the event that carries msg to client. It is not sealed yet.
func (s *Server) sign(ctx context.Context, client nostr.PubKey, msg jsonrpc.Message, tags ...[]string) (nostr.Event, error) {
	content, err := core.EncodeContent(msg)
	if err != nil {
		return nostr.Event{}, err
	}
	return signer.Sign(ctx, s.opts.Signer, core.NewMessageTemplate(client.Hex(), content, tags...))
}

// publish sends msg to client, in a gift wrap of wrapKind or in plaintext.
func (s *Server) publish(ctx context.Context, client nostr.PubKey, wrapKind int, msg jsonrpc.Message, tags ...[]string) error {
	evt, err := s.sign(ctx, client, msg, tags...)
	if err != nil {
		return err
	}
	sealed, err := seal(evt, client, wrapKind)
	if err != nil {
		return err
	}
	return s.opts.Pool.Publish(ctx, s.opts.Relays, sealed)
}

// messageParams holds the parameters that the server itself looks at. Which of
// them are set depends on the method.
type messageParams struct {
	Meta          map[string]any `json:"_meta"`
	ProgressToken any            `json:"progressToken"`
	RequestID     any            `json:"requestId"`
}

// readParams reads the parameters of a request or notification. Those that are
// missing or invalid stay empty: judging the message is up to the MCP side.
func readParams(msg jsonrpc.Message) messageParams {
	var params messageParams
	if request, ok := msg.(*jsonrpc.Request); ok {
		_ = json.Unmarshal(request.Params, &params)
	}
	return params
}

// toID turns a JSON string or number into an id. MCP allows the same values for
// request ids and progress tokens. For anything else, IsValid on the id is false.
func toID(value any) jsonrpc.ID {
	id, err := jsonrpc.MakeID(value)
	if err != nil {
		return jsonrpc.ID{}
	}
	return id
}

// needsState reports whether a session that begins with request must start out
// initialized, because the client skipped the handshake of MCP 2025-11-25 and
// earlier. Later versions have none: their clients begin with server/discover or
// name the version in _meta, and the MCP server handles both by itself.
func needsState(request jsonrpc.Message) bool {
	switch core.Method(request) {
	case core.MethodInitialize, core.MethodDiscover:
		return false
	}
	version, _ := readParams(request).Meta[mcp.MetaKeyProtocolVersion].(string)
	return version < core.PerRequestProtocolVersion // versions are dates, and "" sorts first
}

// statelessState is what the handshake would have left behind.
func statelessState() *mcp.ServerSessionState {
	return &mcp.ServerSessionState{
		InitializeParams: &mcp.InitializeParams{
			ProtocolVersion: core.StatelessProtocolVersion,
			ClientInfo:      &mcp.Implementation{Name: "contextvm-stateless-client", Version: "unknown"},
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
	requests       map[jsonrpc.ID]*clientRequest // the client's requests, by the id that the MCP side sees
	requestCount   int                           // how many requests arrived so far
	pending        map[string]pendingRequest     // our requests to the client, by event id
	lastUsed       time.Time
	commonTagsSent bool
	retired        bool // closes once no request is open

	wrapKind        int  // of the client's latest message, or plaintext
	clientEphemeral bool // the client supports ephemeral gift wraps
}

// clientRequest is a request from the client that has no response yet. The fields
// below number change, so hold the connection's mu to use them.
type clientRequest struct {
	eventID       string
	wrapKind      int        // of its gift wrap, or plaintext
	id            jsonrpc.ID // the client's own id
	progressToken jsonrpc.ID // not valid if the client did not ask for progress
	number        int        // a newer request has a higher number

	answering bool // its response is being sent
	failed    bool // its response could not be sent; the MCP side may try again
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

	err := c.send(ctx, msg)
	if err != nil && c.closed() {
		return mcp.ErrConnectionClosed
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errRejected, err)
	}
	return nil
}

func (c *serverConn) send(ctx context.Context, msg jsonrpc.Message) (err error) {
	var request *clientRequest // the client's request that msg belongs to
	switch m := msg.(type) {
	case *jsonrpc.Response:
		request = c.startAnswer(m.ID)
		if request == nil {
			return errors.New("the response matches no open request, or the client cancelled it")
		}
		defer func() { c.finishAnswer(m.ID, request, err == nil) }()
		response := *m
		response.ID = request.id
		msg = &response
	case *jsonrpc.Request:
		switch m.Method {
		case core.MethodProgress:
			request = c.progressRequest(toID(readParams(m).ProgressToken))
		case core.MethodCancelled:
			c.forgetPending(toID(readParams(m).RequestID))
		}
	}

	var tags [][]string
	if request != nil {
		tags = append(tags, []string{core.TagEvent, request.eventID})
	}
	commonTags := c.takeCommonTags()
	tags = append(tags, commonTags...)

	err = c.publish(ctx, msg, c.outboundKind(request), tags)
	if err != nil {
		if len(commonTags) > 0 {
			c.returnCommonTags()
		}
		c.server.opts.Logger.Warn("could not send a message", "client", c.client.Hex(), "error", err)
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastUsed = time.Now()
	return nil
}

// outboundKind returns the gift wrap kind for a message that belongs to request, or
// to none if that is nil.
func (c *serverConn) outboundKind(request *clientRequest) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	wrapKind := c.wrapKind
	if request != nil {
		wrapKind = request.wrapKind
	}
	return c.server.replyKind(wrapKind, c.clientEphemeral)
}

func (c *serverConn) publish(ctx context.Context, msg jsonrpc.Message, wrapKind int, tags [][]string) error {
	if !core.IsRequest(msg) {
		return c.server.publish(ctx, c.client, wrapKind, msg, tags...)
	}
	evt, err := c.server.sign(ctx, c.client, msg, tags...)
	if err != nil {
		return err
	}
	sealed, err := seal(evt, c.client, wrapKind)
	if err != nil {
		return err
	}

	// The response can arrive before a relay confirms the request, and some relays
	// never confirm. So expect the response from now on, and let it end Publish.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.addPending(evt.ID.Hex(), pendingRequest{id: core.RequestID(msg), stopPublish: cancel})
	if err := c.server.opts.Pool.Publish(ctx, c.server.opts.Relays, sealed); err != nil {
		if _, unanswered := c.takePending(evt.ID.Hex()); unanswered {
			return err
		}
	}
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
func (c *serverConn) deliver(in received, msg jsonrpc.Message) error {
	eventID := in.event.ID.Hex()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastUsed = time.Now()
	c.wrapKind = in.wrapKind
	if capabilitiesIn(in.event).EphemeralEncryption {
		c.clientEphemeral = true
	}

	id := core.RequestID(msg)
	if core.IsRequest(msg) {
		// Two programs that share a key can use the same id at the same time. The MCP SDK would
		// reject the second request, so that one gets its event id instead.
		if earlier := c.requests[id]; earlier != nil && !earlier.failed {
			unique, err := jsonrpc.MakeID(eventID)
			if err != nil {
				return fmt.Errorf("replacing a request id: %w", err)
			}
			request := *msg.(*jsonrpc.Request)
			request.ID = unique
			msg = &request
		}
		c.requestCount++
		c.requests[core.RequestID(msg)] = &clientRequest{
			eventID:       eventID,
			wrapKind:      in.wrapKind,
			id:            id,
			progressToken: toID(readParams(msg).Meta["progressToken"]),
			number:        c.requestCount,
		}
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
		delete(c.requests, toID(readParams(msg).RequestID)) // it gets no response
	}
	return nil
}

// startAnswer returns the request that a response is for. It returns nil when there
// is none, or when another Write is answering it right now.
func (c *serverConn) startAnswer(id jsonrpc.ID) *clientRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	request := c.requests[id]
	if request == nil || request.answering {
		return nil
	}
	request.answering = true
	request.failed = false
	return request
}

// finishAnswer forgets a request that got its response. If sending failed, the
// request stays for another try, but no longer keeps the session open.
func (c *serverConn) finishAnswer(id jsonrpc.ID, request *clientRequest, sent bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	request.answering = false
	request.failed = !sent
	if sent && c.requests[id] == request { // else the client cancelled it, and may have used id again
		delete(c.requests, id)
	}
	if c.retired && c.openRequests() == 0 {
		c.cancel()
	}
}

// openRequests counts the requests that still keep the session open. The caller
// holds c.mu.
func (c *serverConn) openRequests() int {
	open := 0
	for _, request := range c.requests {
		if !request.failed {
			open++
		}
	}
	return open
}

// retire closes the connection as soon as no request is open.
func (c *serverConn) retire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retired = true
	if c.openRequests() == 0 {
		c.cancel()
	}
}

// progressRequest returns the request that has this progress token, or nil. If the
// client used the token more than once, it is the newest request, as in the
// TypeScript SDK.
func (c *serverConn) progressRequest(token jsonrpc.ID) *clientRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	var newest *clientRequest
	for _, request := range c.requests {
		if !token.IsValid() || request.progressToken != token {
			continue
		}
		if newest == nil || request.number > newest.number {
			newest = request
		}
	}
	return newest
}

func (c *serverConn) addPending(eventID string, request pendingRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending[eventID] = request
}

// takePending removes one of our requests and returns its JSON-RPC id.
func (c *serverConn) takePending(eventID string) (jsonrpc.ID, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	request, ok := c.pending[eventID]
	if ok {
		request.stopPublish()
		delete(c.pending, eventID)
	}
	return request.id, ok
}

// forgetPending removes one of our requests that the MCP side cancelled.
func (c *serverConn) forgetPending(id jsonrpc.ID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for eventID, request := range c.pending {
		if request.id == id {
			delete(c.pending, eventID)
		}
	}
}

// takeCommonTags returns the common tags once, for the first message.
func (c *serverConn) takeCommonTags() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.commonTagsSent {
		return nil
	}
	c.commonTagsSent = true
	return c.server.commonTags
}

// returnCommonTags leaves the common tags to the next message, because the one
// that had them was not sent.
func (c *serverConn) returnCommonTags() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.commonTagsSent = false
}

func (c *serverConn) busy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.openRequests() > 0
}

func (c *serverConn) idleSince() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastUsed
}
