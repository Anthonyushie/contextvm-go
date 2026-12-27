package memrelay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/internal/queue"
	"github.com/Anthonyushie/contextvm-go/relay"
)

var (
	errClosed = errors.New("the relay pool is closed")
	errNoURLs = errors.New("no relay urls")
)

// Pool is an in-memory relay.Pool. Each url is a separate relay that exists as
// soon as it is used. Unlike real relays, it always delivers events in order.
type Pool struct {
	mu     sync.Mutex
	closed bool
	stored map[string][]nostr.Event // by relay url
	subs   map[*subscription]bool
}

var _ relay.Pool = (*Pool)(nil)

type subscription struct {
	urls   []string
	filter nostr.Filter
	seen   *relay.Dedup
	events chan<- nostr.Event
	done   <-chan struct{}
	cancel context.CancelFunc
}

// New returns a Pool whose relays are all empty.
func New() *Pool {
	return &Pool{stored: make(map[string][]nostr.Event), subs: make(map[*subscription]bool)}
}

// Publish implements relay.Pool. Like a real relay, it refuses an event whose id
// or signature is wrong.
func (p *Pool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	if len(urls) == 0 {
		return fmt.Errorf("publishing event: %w", errNoURLs)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("publishing event: %w", err)
	}
	if !evt.CheckID() || !evt.VerifySignature() {
		return errors.New("publishing event: the id or signature is wrong")
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return fmt.Errorf("publishing event: %w", errClosed)
	}
	for _, url := range urls {
		p.stored[url] = store(p.stored[url], evt)
	}
	for sub := range p.subs {
		if sub.usesAny(urls) && sub.filter.Matches(evt) {
			sub.deliver(evt)
		}
	}
	return nil
}

// Subscribe implements relay.Pool.
func (p *Pool) Subscribe(ctx context.Context, urls []string, f nostr.Filter) (<-chan nostr.Event, error) {
	if len(urls) == 0 {
		return nil, fmt.Errorf("subscribing: %w", errNoURLs)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("subscribing: %w", err)
	}

	// Hold the lock until the end, so no event falls between stored and live.
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, fmt.Errorf("subscribing: %w", errClosed)
	}

	ctx, cancel := context.WithCancel(ctx)
	events := make(chan nostr.Event)
	out := make(chan nostr.Event)
	sub := &subscription{
		urls:   slices.Clone(urls),
		filter: f.Clone(),
		seen:   relay.NewDedup(core.DedupSize),
		events: events,
		done:   ctx.Done(),
		cancel: cancel,
	}
	p.subs[sub] = true
	go func() {
		queue.Run(ctx, events, out)
		cancel()
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.subs, sub)
	}()

	for _, url := range sub.urls {
		for _, evt := range query(p.stored[url], sub.filter) {
			sub.deliver(evt)
		}
	}
	return out, nil
}

// Close implements relay.Pool.
func (p *Pool) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for sub := range p.subs {
		sub.cancel()
	}
	return nil
}

func (s *subscription) usesAny(urls []string) bool {
	for _, url := range urls {
		if slices.Contains(s.urls, url) {
			return true
		}
	}
	return false
}

// deliver hands evt to the subscriber's queue, unless it was delivered before.
func (s *subscription) deliver(evt nostr.Event) {
	if !s.seen.Add(evt.ID) {
		return
	}
	select {
	case s.events <- evt:
	case <-s.done:
	}
}

// store returns events with evt added according to the rules for its kind.
func store(events []nostr.Event, evt nostr.Event) []nostr.Event {
	if evt.Kind.IsEphemeral() {
		return events
	}
	for i, old := range events {
		if old.ID == evt.ID {
			return events
		}
		if isReplaceable(evt.Kind) && old.Kind == evt.Kind && old.PubKey == evt.PubKey {
			if compare(evt, old) < 0 {
				events[i] = evt
			}
			return events
		}
	}
	return append(events, evt)
}

func isReplaceable(kind nostr.Kind) bool {
	return kind == core.KindProfile || kind == core.KindRelayList ||
		(kind >= core.KindServerAnnouncement && kind <= core.KindPromptsList)
}

// query returns the events that match f, newest first, up to its limit.
func query(events []nostr.Event, f nostr.Filter) []nostr.Event {
	var found []nostr.Event
	for _, evt := range events {
		if f.Matches(evt) {
			found = append(found, evt)
		}
	}
	slices.SortFunc(found, compare)
	if f.LimitZero {
		return nil
	}
	if f.Limit > 0 && len(found) > f.Limit {
		found = found[:f.Limit]
	}
	return found
}

// compare sorts newer events first. For events created in the same second, the
// lower id comes first, as NIP-01 says.
func compare(a, b nostr.Event) int {
	if a.CreatedAt != b.CreatedAt {
		if a.CreatedAt > b.CreatedAt {
			return -1
		}
		return 1
	}
	return bytes.Compare(a.ID[:], b.ID[:])
}
