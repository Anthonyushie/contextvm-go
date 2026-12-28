package transport

import (
	"context"
	"log/slog"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
)

// admit moves the events from the relays to waiting. It drops those that are too large, and those
// that arrive while waiting is full. So nobody can fill our memory with events, even when we handle
// them slowly, for example because a bunker (NIP-46) decrypts them.
//
// It returns when events closes or ctx ends, and closes waiting.
func admit(ctx context.Context, events <-chan nostr.Event, waiting chan<- nostr.Event, log *slog.Logger) {
	defer close(waiting)
	for {
		select {
		case evt, ok := <-events:
			if !ok {
				return
			}
			if len(evt.Content) > core.MaxContentSize {
				log.Warn("dropped an event that is too large", "event", evt.ID.Hex(), "bytes", len(evt.Content))
				continue
			}
			select {
			case waiting <- evt:
			default:
				log.Warn("dropped an event, because too many are waiting", "event", evt.ID.Hex())
			}
		case <-ctx.Done():
			return
		}
	}
}
