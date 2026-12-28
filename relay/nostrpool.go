package relay

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/internal/queue"
)

const (
	confirmTimeout = 5 * time.Second // how long Subscribe waits for the relays
	minRetryWait   = time.Second     // between attempts to subscribe
	maxRetryWait   = time.Minute

	// These values are the same as in the TypeScript SDK.
	publishRetryWait = 500 * time.Millisecond // between attempts to publish
	publishLogWait   = 10 * time.Second       // between warnings about failed attempts
	maxEventMessage  = 128 * 1024             // bytes of the message that carries an event
	pingInterval     = 2 * time.Minute        // between checks that a relay still answers
	pingTimeout      = 20 * time.Second
)

var (
	errClosed   = errors.New("the relay pool is closed")
	errRejected = errors.New("the relay refused the event")
	errNoAnswer = errors.New("no answer yet")
)

// NostrPool is the Pool that talks to real relays. It keeps one connection per
// relay.
//
// It uses the library's Relay type and not its Pool type, because that Pool
// loses the events sent while a relay was disconnected and leaves a goroutine
// behind every time it fails to connect.
type NostrPool struct {
	ctx    context.Context // ends when the pool closes
	cancel context.CancelFunc
	log    *slog.Logger
	client *http.Client // opens the connections, tests replace it

	mu          sync.Mutex
	connections map[string]*connection   // by relay url
	connected   map[string]chan struct{} // see nextConnection, by relay url
}

var _ Pool = (*NostrPool)(nil)

// connection is one attempt to connect to a relay. Read relay and err only after
// ready is closed.
type connection struct {
	ready chan struct{}
	relay *nostr.Relay
	err   error
}

// NewNostrPool returns a Pool that connects to relays when they are first used.
// Set CVM_DEBUG=1 to log every event it sends and receives.
func NewNostrPool() *NostrPool {
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.Default()
	if os.Getenv("CVM_DEBUG") == "1" {
		log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return &NostrPool{
		ctx:         ctx,
		cancel:      cancel,
		log:         log,
		client:      &http.Client{Transport: &http.Transport{}},
		connections: make(map[string]*connection),
		connected:   make(map[string]chan struct{}),
	}
}

// Close implements Pool.
func (p *NostrPool) Close() error {
	p.cancel()
	return nil
}

// Publish implements Pool. Slower relays still get the event after Publish
// returns, even if ctx ends first.
func (p *NostrPool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	urls, err := cleanURLs(urls)
	if err != nil {
		return fmt.Errorf("publishing event: %w", err)
	}
	if p.ctx.Err() != nil {
		return fmt.Errorf("publishing event: %w", errClosed)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("publishing event: %w", err)
	}
	message, err := nostr.EventEnvelope{Event: evt}.MarshalJSON()
	if err != nil {
		return fmt.Errorf("publishing event: %w", err)
	}
	if len(message) > maxEventMessage {
		return fmt.Errorf("publishing event: it takes %d bytes, more than the limit of %d", len(message), maxEventMessage)
	}
	p.log.Debug("event sent", "relays", urls, "event", evt)

	var logged time.Time
	for {
		err := p.publishOnce(ctx, urls, evt)
		if err == nil {
			return nil
		}
		if errors.Is(err, errRejected) {
			return fmt.Errorf("publishing event: %w", err)
		}
		if ctx.Err() == nil && p.ctx.Err() == nil && time.Since(logged) >= publishLogWait {
			p.log.Warn("no relay accepted the event yet, will retry", "event", evt.ID.Hex(), "error", err)
			logged = time.Now()
		}
		select {
		case <-time.After(publishRetryWait):
		case <-ctx.Done():
			return fmt.Errorf("publishing event: no relay accepted it in time: %w", errors.Join(ctx.Err(), err))
		case <-p.ctx.Done():
			return fmt.Errorf("publishing event: %w", errClosed)
		}
	}
}

// publishOnce sends evt to every relay and waits until one accepts it or all have
// failed. The error is errRejected if a relay refused evt.
func (p *NostrPool) publishOnce(ctx context.Context, urls []string, evt nostr.Event) error {
	// These goroutines always finish: the library gives up after 7 s to connect
	// and 7 s to get an answer, and results has room for every relay.
	background := context.WithoutCancel(ctx)
	results := make(chan error, len(urls))
	for _, url := range urls {
		go func() {
			results <- p.publishTo(background, url, evt)
		}()
	}

	var errs []error
	for range urls {
		select {
		case err := <-results:
			if err == nil {
				return nil
			}
			errs = append(errs, err)
		case <-ctx.Done():
			return errors.Join(append(errs, errNoAnswer)...)
		case <-p.ctx.Done():
			return errors.Join(append(errs, errNoAnswer)...)
		}
	}
	return errors.Join(errs...)
}

func (p *NostrPool) publishTo(ctx context.Context, url string, evt nostr.Event) error {
	relay, err := p.connect(ctx, url)
	if err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	err = relay.Publish(ctx, evt)
	if err == nil {
		return nil
	}
	// The library reports a refusal as "msg: <reason>". Its other errors mean that
	// the relay did not answer.
	if reason, refused := strings.CutPrefix(err.Error(), "msg: "); refused {
		return fmt.Errorf("%s: %w: %s", url, errRejected, reason)
	}
	return fmt.Errorf("%s: %w", url, err)
}

// Subscribe implements Pool. A relay that cannot be reached is retried until ctx
// ends, so an unreachable relay delays Subscribe but is not an error.
func (p *NostrPool) Subscribe(ctx context.Context, urls []string, f nostr.Filter) (<-chan nostr.Event, error) {
	urls, err := cleanURLs(urls)
	if err != nil {
		return nil, fmt.Errorf("subscribing: %w", err)
	}

	// End the subscription when ctx ends or when the pool closes.
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(p.ctx, cancel)

	events := make(chan nostr.Event)
	out := make(chan nostr.Event)
	go func() {
		queue.Run(ctx, events, out)
		stop()
		cancel()
	}()

	confirmed := make(chan struct{}, len(urls))
	seen := NewDedup(core.DedupSize)
	for _, url := range urls {
		s := &subscription{
			pool:      p,
			url:       url,
			filter:    f.Clone(),
			seen:      seen,
			events:    events,
			confirmed: confirmed,
		}
		go s.run(ctx)
	}

	timeout := time.NewTimer(confirmTimeout)
	defer timeout.Stop()
	for i := range urls {
		select {
		case <-confirmed:
		case <-timeout.C:
			p.log.Warn("some relays have not confirmed the subscription yet", "confirmed", i, "relays", len(urls))
			return out, nil
		case <-ctx.Done():
			if p.ctx.Err() != nil {
				return nil, fmt.Errorf("subscribing: %w", errClosed)
			}
			return nil, fmt.Errorf("subscribing: %w", ctx.Err())
		}
	}
	return out, nil
}

// connect returns the open connection to url, or makes one. Callers that need the
// same relay at the same time share one attempt.
func (p *NostrPool) connect(ctx context.Context, url string) (*nostr.Relay, error) {
	p.mu.Lock()
	c := p.connections[url]
	if c == nil {
		c = &connection{ready: make(chan struct{})}
		p.connections[url] = c
		go p.keepConnection(url, c)
	}
	p.mu.Unlock()

	select {
	case <-c.ready:
		return c.relay, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// nextConnection returns a channel that closes when the pool connects to url the
// next time.
func (p *NostrPool) nextConnection(url string) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.connected[url] == nil {
		p.connected[url] = make(chan struct{})
	}
	return p.connected[url]
}

// announceConnection closes the channel that nextConnection returned for url.
func (p *NostrPool) announceConnection(url string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.connected[url] != nil {
		close(p.connected[url])
		delete(p.connected, url)
	}
}

// keepConnection connects to url and waits until the connection is lost or the
// pool closes. Then it forgets c, so that the next connect tries again.
func (p *NostrPool) keepConnection(url string, c *connection) {
	relay := nostr.NewRelay(context.Background(), url, nostr.RelayOptions{
		NoticeHandler: func(_ *nostr.Relay, notice string) {
			p.log.Warn("notice from relay", "relay", url, "notice", notice)
		},
	})
	// If the pool closes while we connect, the HTTP client can still finish the connection. It then
	// keeps the connection for later, unless we tell it that there is no later.
	defer p.client.CloseIdleConnections()
	// Closing also stops a goroutine that NewRelay starts.
	defer relay.Close()

	c.relay, c.err = relay, relay.ConnectWithClient(p.ctx, p.client)
	if c.err == nil {
		p.announceConnection(url)
	}
	close(c.ready)
	if c.err == nil {
		p.watch(url, relay)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.connections, url)
}

// watch returns when the connection is lost or stops working, or when the pool
// closes.
func (p *NostrPool) watch(url string, relay *nostr.Relay) {
	for {
		select {
		case <-time.After(pingInterval):
			if !p.answers(relay) {
				p.log.Warn("the relay stopped answering, will reconnect", "relay", url)
				return
			}
		case <-relay.Context().Done():
			return
		case <-p.ctx.Done():
			return
		}
	}
}

// answers reports whether relay still answers requests. A relay can stop doing so
// while the connection looks fine.
func (p *NostrPool) answers(relay *nostr.Relay) bool {
	ctx, cancel := context.WithTimeout(p.ctx, pingTimeout)
	defer cancel()
	nothing := nostr.Filter{IDs: []nostr.ID{{}}, LimitZero: true}
	sub, err := relay.Subscribe(ctx, nothing, nostr.SubscriptionOptions{MaxWaitForEOSE: math.MaxInt64})
	if err != nil {
		return false
	}
	select {
	case <-sub.EndOfStoredEvents:
	case <-sub.Context.Done(): // timeout, lost connection, or the relay refused, which is an answer too
	}
	return ctx.Err() == nil && relay.IsConnected()
}

// subscription keeps one filter subscribed on one relay.
type subscription struct {
	pool      *NostrPool
	url       string
	filter    nostr.Filter
	seen      *Dedup             // shared by all relays of one Subscribe call
	events    chan<- nostr.Event // shared by all relays of one Subscribe call
	confirmed chan<- struct{}    // gets one value, at the first EOSE

	isConfirmed bool
	newest      nostr.Timestamp // of the events from this relay, never later than now
	reconnected <-chan struct{} // closes when the pool has a newer connection than we used
}

// run subscribes, and subscribes again whenever the relay is lost, until ctx ends.
func (s *subscription) run(ctx context.Context) {
	wait := minRetryWait
	for {
		live, err := s.follow(ctx)
		if ctx.Err() != nil {
			return
		}
		if live {
			wait = minRetryWait
		}
		s.pool.log.Warn("not subscribed, will retry", "relay", s.url, "wait", wait, "error", err)
		select {
		case <-time.After(wait):
		case <-s.reconnected:
			// Publish reached the relay before us. The answer can come at once.
		case <-ctx.Done():
			return
		}
		wait = min(wait*2, maxRetryWait)
	}
}

// follow subscribes once and forwards events until the subscription ends. It
// reports whether the relay confirmed the subscription, and why it ended.
func (s *subscription) follow(ctx context.Context) (live bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	s.reconnected = s.pool.nextConnection(s.url)
	relay, err := s.pool.connect(ctx, s.url)
	if err != nil {
		return false, err
	}
	s.reconnected = s.pool.nextConnection(s.url)

	// After a lost connection, do not ask for the whole session again. A filter
	// without since wants all of history, so it stays as it is.
	filter := s.filter
	if filter.Since != 0 {
		filter.Since = max(filter.Since, s.newest-nostr.Timestamp(core.ResumeWindow/time.Second))
	}
	sub, err := relay.Subscribe(ctx, filter, nostr.SubscriptionOptions{
		// Turn off the library's fake EOSE. Subscribe has its own timeout.
		MaxWaitForEOSE: math.MaxInt64,
	})
	if err != nil {
		return false, err
	}

	for {
		select {
		case evt, ok := <-sub.Events:
			if !ok {
				return live, fmt.Errorf("subscription ended: %w", context.Cause(sub.Context))
			}
			s.pool.log.Debug("event received", "relay", s.url, "event", evt)
			// The library already checked the signature, but not the id.
			if !evt.CheckID() {
				s.pool.log.Warn("dropped an event with a wrong id", "relay", s.url, "id", evt.ID)
				continue
			}
			if evt.CreatedAt <= nostr.Now() {
				s.newest = max(s.newest, evt.CreatedAt)
			}
			if !s.seen.Add(evt.ID) {
				continue
			}
			select {
			case s.events <- evt:
			case <-ctx.Done():
				return live, ctx.Err()
			}
		case <-sub.EndOfStoredEvents:
			live = true
			if !s.isConfirmed {
				s.isConfirmed = true
				s.confirmed <- struct{}{}
			}
		case reason := <-sub.ClosedReason:
			return live, fmt.Errorf("relay closed the subscription: %s", reason)
		}
	}
}

// cleanURLs normalizes urls and removes repeats.
func cleanURLs(urls []string) ([]string, error) {
	var clean []string
	for _, url := range urls {
		normalized := nostr.NormalizeURL(url)
		if normalized == "" {
			return nil, fmt.Errorf("invalid relay url %q", url)
		}
		if !slices.Contains(clean, normalized) {
			clean = append(clean, normalized)
		}
	}
	if len(clean) == 0 {
		return nil, errors.New("no relay urls")
	}
	return clean, nil
}
