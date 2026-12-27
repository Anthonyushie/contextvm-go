package relay

import (
	"context"

	"fiatjaf.com/nostr"
)

// Pool publishes events to relays and receives events from them. Its methods
// are safe for concurrent use.
//
// Every event a Pool delivers has a valid id and signature. Events can arrive
// out of order, even when they come from the same relay.
type Pool interface {
	// Publish sends evt to every url. It returns nil if at least one relay accepted it,
	// otherwise an error that lists each relay's error.
	Publish(ctx context.Context, urls []string, evt nostr.Event) error
	// Subscribe returns events matching f from all urls, deduplicated by id. It returns once every
	// relay has confirmed the subscription (EOSE) or after 5 s. The channel closes when ctx ends.
	Subscribe(ctx context.Context, urls []string, f nostr.Filter) (<-chan nostr.Event, error)
	// Close ends every subscription. The Pool cannot be used afterwards.
	Close() error
}
