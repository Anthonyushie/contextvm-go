package transport

import (
	"context"
	"log/slog"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/giftwrap"
	"github.com/Anthonyushie/contextvm-go/relay"
)

// plaintext stands for the gift wrap kind of a message that is not encrypted.
const plaintext = 0

// received is a kind 25910 event from a peer, and the form in which it arrived.
type received struct {
	event    nostr.Event
	wrapKind int // of its gift wrap, or plaintext
}

// opener opens the events that arrive from the relays, for a client or a server.
type opener struct {
	signer nostr.Keyer
	pubKey nostr.PubKey // our own
	mode   core.EncryptionMode
	seen   *relay.Dedup // gift wraps, not the messages in them
}

func newOpener(k nostr.Keyer, pubKey nostr.PubKey, mode core.EncryptionMode) *opener {
	return &opener{signer: k, pubKey: pubKey, mode: mode, seen: relay.NewDedup(core.DedupSize)}
}

// open returns the message in evt, after decrypting it if necessary. The result is
// false for an event that has to be dropped. log then says why.
//
// The id and signature of evt must have been checked. The caller still has to drop
// repeated messages, because the same message can arrive in several gift wraps.
func (o *opener) open(ctx context.Context, evt nostr.Event, log *slog.Logger) (received, bool) {
	encrypted := evt.Kind != core.KindMessage
	if !o.mode.Accepts(encrypted) {
		log.Warn("ignored a message because of our encryption mode", "mode", o.mode.String(), "encrypted", encrypted)
		return received{}, false
	}
	if !encrypted {
		return received{event: evt, wrapKind: plaintext}, true
	}
	if !o.seen.Add(evt.ID) {
		log.Debug("ignored a duplicate gift wrap")
		return received{}, false
	}

	ctx, cancel := context.WithTimeout(ctx, core.Timeout) // a bunker may never answer
	defer cancel()
	inner, err := giftwrap.Unwrap(ctx, evt, o.signer)
	if err != nil {
		log.Warn("dropped a gift wrap", "error", err)
		return received{}, false
	}
	if !addressedTo(inner, o.pubKey) {
		log.Warn("dropped a gift wrap: the message in it was written to someone else", "from", inner.PubKey.Hex())
		return received{}, false
	}
	log.Debug("opened a gift wrap", "message", inner.ID.Hex(), "from", inner.PubKey.Hex())
	return received{event: inner, wrapKind: int(evt.Kind)}, true
}

// addressedTo reports whether a p tag of evt names pubKey. Without this check, anyone
// who receives a message could wrap it again for us, and we would take it as sent to
// us. An event without p tags passes, as in the TypeScript SDK.
func addressedTo(evt nostr.Event, pubKey nostr.PubKey) bool {
	hasTag := false
	for tag := range evt.Tags.FindAll(core.TagPubKey) {
		if tag[1] == pubKey.Hex() {
			return true
		}
		hasTag = true
	}
	return !hasTag
}

// seal returns evt the way it goes to the relays: unchanged if wrapKind is plaintext,
// otherwise in a gift wrap for recipient.
func seal(evt nostr.Event, recipient nostr.PubKey, wrapKind int) (nostr.Event, error) {
	if wrapKind == plaintext {
		return evt, nil
	}
	return giftwrap.Wrap(evt, recipient, nostr.Kind(wrapKind))
}

// capabilitiesIn returns what the sender of evt says it supports.
func capabilitiesIn(evt nostr.Event) core.PeerCapabilities {
	return core.LearnCapabilities(plainTags(evt))
}

// plainTags returns the tags of evt in the form that package core uses.
func plainTags(evt nostr.Event) [][]string {
	tags := make([][]string, 0, len(evt.Tags))
	for _, tag := range evt.Tags {
		tags = append(tags, tag)
	}
	return tags
}
