package giftwrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip44"

	"github.com/Anthonyushie/contextvm-go/core"
)

// Wrap seals an already-signed kind 25910 event for recipient inside a kind 1059 or
// 21059 event. A new random key signs each wrap, so a wrap does not show who sent it.
//
// Wrap does not check inner. Unwrap rejects it if it has another kind or is not signed.
func Wrap(inner nostr.Event, recipient nostr.PubKey, kind nostr.Kind) (nostr.Event, error) {
	if !isWrapKind(kind) {
		return nostr.Event{}, fmt.Errorf("wrapping event: kind %d is not a gift wrap", int(kind))
	}
	plaintext, err := inner.MarshalJSON()
	if err != nil {
		return nostr.Event{}, fmt.Errorf("wrapping event: encoding it: %w", err)
	}

	key := nostr.Generate()
	conversationKey, err := nip44.GenerateConversationKey(recipient, key)
	if err != nil {
		return nostr.Event{}, fmt.Errorf("wrapping event: %w", err)
	}
	ciphertext, err := nip44.Encrypt(string(plaintext), conversationKey)
	if err != nil {
		return nostr.Event{}, fmt.Errorf("wrapping event: encrypting it: %w", err)
	}

	wrap := nostr.Event{
		Kind:      kind,
		CreatedAt: nostr.Now(), // receivers subscribe from now on, so never an earlier time
		Tags:      nostr.Tags{{core.TagPubKey, recipient.Hex()}},
		Content:   ciphertext,
	}
	if err := wrap.Sign(key); err != nil {
		return nostr.Event{}, fmt.Errorf("wrapping event: signing the wrap: %w", err)
	}
	return wrap, nil
}

// Unwrap decrypts wrap with k, the recipient's Keyer, and returns the inner event. Its
// id, signature and kind are checked, so its PubKey is the real sender.
//
// Unwrap does not check the id and signature of wrap itself: they belong to a random
// key and prove nothing.
func Unwrap(ctx context.Context, wrap nostr.Event, k nostr.Keyer) (nostr.Event, error) {
	if !isWrapKind(wrap.Kind) {
		return nostr.Event{}, fmt.Errorf("unwrapping event: kind %d is not a gift wrap", int(wrap.Kind))
	}
	if wrap.Tags.Find(core.TagPubKey) == nil {
		return nostr.Event{}, errors.New("unwrapping event: the wrap has no p tag")
	}
	// The library skips line breaks in the ciphertext, and panics if nothing else is in it.
	if strings.ContainsAny(wrap.Content, "\r\n") {
		return nostr.Event{}, errors.New("unwrapping event: the ciphertext has line breaks")
	}
	plaintext, err := k.Decrypt(ctx, wrap.Content, wrap.PubKey)
	if err != nil {
		return nostr.Event{}, fmt.Errorf("unwrapping event: decrypting it: %w", err)
	}

	var inner nostr.Event
	if err := json.Unmarshal([]byte(plaintext), &inner); err != nil {
		// Leave out err: it quotes the decrypted text, and errors end up in logs.
		return nostr.Event{}, errors.New("unwrapping event: the decrypted text is not an event")
	}
	if inner.Kind != core.KindMessage {
		return nostr.Event{}, fmt.Errorf("unwrapping event: the inner event has kind %d, want %d", int(inner.Kind), core.KindMessage)
	}
	if !inner.CheckID() || !inner.VerifySignature() {
		return nostr.Event{}, errors.New("unwrapping event: the inner event has a wrong id or signature")
	}
	return inner, nil
}

func isWrapKind(kind nostr.Kind) bool {
	return kind == core.KindGiftWrap || kind == core.KindEphemeralGiftWrap
}
