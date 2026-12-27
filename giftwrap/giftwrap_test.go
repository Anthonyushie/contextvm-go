package giftwrap

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip44"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/signer"
)

const request = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

// These keys are fixed, so that inputs that the fuzzer saves keep their meaning.
var (
	senderKey    = nostr.SecretKey{31: 1}
	recipientKey = nostr.SecretKey{31: 2}
	otherKey     = nostr.SecretKey{31: 3}
)

func newKeyer(t *testing.T, key nostr.SecretKey) nostr.Keyer {
	t.Helper()
	k, err := signer.New(t.Context(), key.Hex(), nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	return k
}

// newInner returns an event from the sender to the recipient.
func newInner(t testing.TB, kind nostr.Kind, content string) nostr.Event {
	t.Helper()
	inner := nostr.Event{
		Kind:      kind,
		CreatedAt: nostr.Now(),
		Tags:      nostr.Tags{{"p", recipientKey.Public().Hex()}, {"support_encryption"}},
		Content:   content,
	}
	if err := inner.Sign(senderKey); err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return inner
}

func mustWrap(t testing.TB, inner nostr.Event, recipient nostr.PubKey, kind nostr.Kind) nostr.Event {
	t.Helper()
	wrap, err := Wrap(inner, recipient, kind)
	if err != nil {
		t.Fatalf("Wrap: %v", err)
	}
	return wrap
}

// seal encrypts any text for the recipient. Unlike Wrap it can hold something else than
// an event. The same text always gives the same wrap, which the fuzzer needs.
func seal(t testing.TB, plaintext string) nostr.Event {
	t.Helper()
	conversationKey, err := nip44.GenerateConversationKey(recipientKey.Public(), otherKey)
	if err != nil {
		t.Fatalf("GenerateConversationKey: %v", err)
	}
	ciphertext, err := nip44.Encrypt(plaintext, conversationKey, nip44.WithCustomNonce(bytes.Repeat([]byte{1}, 32)))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	return nostr.Event{
		Kind:    core.KindGiftWrap,
		PubKey:  otherKey.Public(),
		Tags:    nostr.Tags{{"p", recipientKey.Public().Hex()}},
		Content: ciphertext,
	}
}

func TestRoundTrip(t *testing.T) {
	kinds := []struct {
		name string
		kind nostr.Kind
	}{
		{"gift wrap", core.KindGiftWrap},
		{"ephemeral gift wrap", core.KindEphemeralGiftWrap},
	}
	contents := []struct{ name, content string }{
		{"request", request},
		{"empty", ""},
		{"special characters", "\"quotes\" \\ <b>&amp;</b> \n\r\t \u2028 naïve 日本語 🦩"},
		{"longer than the first NIP-44 limit", strings.Repeat("x", 70_000)},
	}
	for _, k := range kinds {
		for _, c := range contents {
			t.Run(k.name+"/"+c.name, func(t *testing.T) {
				inner := newInner(t, core.KindMessage, c.content)
				wrap := mustWrap(t, inner, recipientKey.Public(), k.kind)
				got, err := Unwrap(t.Context(), wrap, newKeyer(t, recipientKey))
				if err != nil {
					t.Fatalf("Unwrap: %v", err)
				}
				if !reflect.DeepEqual(got, inner) {
					t.Errorf("Unwrap returned\n%v, want\n%v", got, inner)
				}
			})
		}
	}
}

// What everybody can see of a message.
func TestWrapOuterEvent(t *testing.T) {
	for _, kind := range []nostr.Kind{core.KindGiftWrap, core.KindEphemeralGiftWrap} {
		inner := newInner(t, core.KindMessage, request)
		wrap := mustWrap(t, inner, recipientKey.Public(), kind)

		if wrap.Kind != kind {
			t.Errorf("kind = %d, want %d", wrap.Kind, kind)
		}
		if want := (nostr.Tags{{"p", recipientKey.Public().Hex()}}); !reflect.DeepEqual(wrap.Tags, want) {
			t.Errorf("tags = %v, want %v", wrap.Tags, want)
		}
		if age := nostr.Now() - wrap.CreatedAt; age < -5 || age > 5 {
			t.Errorf("created_at is %d s ago, want at most 5", age)
		}
		if !wrap.CheckID() || !wrap.VerifySignature() {
			t.Error("the wrap has a wrong id or signature")
		}
		if wrap.PubKey == inner.PubKey || strings.Contains(wrap.String(), inner.PubKey.Hex()) {
			t.Error("the wrap shows the sender")
		}

		again := mustWrap(t, inner, recipientKey.Public(), kind)
		if again.PubKey == wrap.PubKey || again.Content == wrap.Content {
			t.Error("two wraps of the same event have the same key or ciphertext")
		}
	}
}

func TestWrapErrors(t *testing.T) {
	tests := []struct {
		name      string
		recipient nostr.PubKey
		kind      nostr.Kind
	}{
		{"not a gift wrap kind", recipientKey.Public(), core.KindMessage},
		{"kind 0", recipientKey.Public(), 0},
		{"recipient is not a public key", nostr.ZeroPK, core.KindGiftWrap},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wrap, err := Wrap(newInner(t, core.KindMessage, request), tt.recipient, tt.kind)
			if err == nil {
				t.Errorf("Wrap returned %v, want an error", wrap)
			}
		})
	}
}

func TestUnwrapErrors(t *testing.T) {
	// wrapped returns a wrap of a good event that change has modified.
	wrapped := func(change func(wrap *nostr.Event)) nostr.Event {
		wrap := mustWrap(t, newInner(t, core.KindMessage, request), recipientKey.Public(), core.KindGiftWrap)
		change(&wrap)
		return wrap
	}
	// inner returns a wrap of an event that change has modified after it was signed.
	inner := func(change func(inner *nostr.Event)) nostr.Event {
		evt := newInner(t, core.KindMessage, request)
		change(&evt)
		return mustWrap(t, evt, recipientKey.Public(), core.KindGiftWrap)
	}

	const badInner = "wrong id or signature"
	tests := []struct {
		name    string
		wrap    nostr.Event
		wantErr string
	}{
		{"wrong recipient", mustWrap(t, newInner(t, core.KindMessage, request), otherKey.Public(), core.KindGiftWrap), "decrypting it"},
		{"tampered ciphertext", wrapped(func(wrap *nostr.Event) {
			changed := []byte(wrap.Content)
			middle := len(changed) / 2
			if changed[middle] == 'A' {
				changed[middle] = 'B'
			} else {
				changed[middle] = 'A'
			}
			wrap.Content = string(changed)
		}), "decrypting it"},
		{"shortened ciphertext", wrapped(func(wrap *nostr.Event) { wrap.Content = wrap.Content[:len(wrap.Content)-4] }), "decrypting it"},
		{"another key on the wrap", wrapped(func(wrap *nostr.Event) { wrap.PubKey = otherKey.Public() }), "decrypting it"},
		{"no public key on the wrap", wrapped(func(wrap *nostr.Event) { wrap.PubKey = nostr.ZeroPK }), "decrypting it"},
		{"empty ciphertext", wrapped(func(wrap *nostr.Event) { wrap.Content = "" }), "decrypting it"},
		{"ciphertext of line breaks", wrapped(func(wrap *nostr.Event) { wrap.Content = strings.Repeat("\n", 132) }), "line breaks"},
		{"ciphertext of carriage returns", wrapped(func(wrap *nostr.Event) { wrap.Content = strings.Repeat("\r", 132) }), "line breaks"},

		{"wrap of the wrong kind", wrapped(func(wrap *nostr.Event) { wrap.Kind = core.KindMessage }), "is not a gift wrap"},
		{"no tags", wrapped(func(wrap *nostr.Event) { wrap.Tags = nil }), "no p tag"},
		{"p tag without a value", wrapped(func(wrap *nostr.Event) { wrap.Tags = nostr.Tags{{"p"}} }), "no p tag"},

		{"inner event with a bad signature", inner(func(evt *nostr.Event) { evt.Sig[0] ^= 1 }), badInner},
		{"inner event without a signature", inner(func(evt *nostr.Event) { evt.Sig = [64]byte{} }), badInner},
		{"inner event with a wrong id", inner(func(evt *nostr.Event) { evt.ID[0] ^= 1 }), badInner},
		{"inner event with changed content", inner(func(evt *nostr.Event) { evt.Content += " "; evt.SetID() }), badInner},
		{"inner event with someone else's key", inner(func(evt *nostr.Event) { evt.PubKey = otherKey.Public(); evt.SetID() }), badInner},
		{"inner event of the wrong kind", mustWrap(t, newInner(t, 1, request), recipientKey.Public(), core.KindGiftWrap), "has kind 1, want 25910"},
		{"wrap inside a wrap", wrapped(func(wrap *nostr.Event) {
			*wrap = mustWrap(t, *wrap, recipientKey.Public(), core.KindGiftWrap)
		}), "has kind 1059, want 25910"},

		{"JSON-RPC message without an event", seal(t, request), "is not an event"},
		{"null", seal(t, "null"), "has kind 0, want 25910"},
		{"not JSON", seal(t, "hello"), "is not an event"},
		{"text after the event", seal(t, newInner(t, core.KindMessage, request).String()+"x"), "is not an event"},
	}
	recipient := newKeyer(t, recipientKey)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Unwrap(t.Context(), tt.wrap, recipient)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Unwrap error = %v, want %q", err, tt.wantErr)
			}
			if !reflect.DeepEqual(got, nostr.Event{}) {
				t.Errorf("Unwrap returned %v with its error", got)
			}
		})
	}
}

// Errors end up in logs, and the decrypted text must not.
func TestUnwrapErrorKeepsSecret(t *testing.T) {
	wrap := seal(t, `{"kind":25910,"created_at":"my secret"}`)
	_, err := Unwrap(t.Context(), wrap, newKeyer(t, recipientKey))
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("Unwrap error = %v, want one without the decrypted text", err)
	}
}

// FuzzUnwrap checks that Unwrap never panics, and only returns verified messages. With
// sealed, content is encrypted first: a stranger can send us any text that way.
func FuzzUnwrap(f *testing.F) {
	pubKey := otherKey.Public()
	inner := newInner(f, core.KindMessage, request)
	wrap := mustWrap(f, inner, recipientKey.Public(), core.KindGiftWrap)
	f.Add(uint16(core.KindGiftWrap), wrap.PubKey[:], wrap.Content, false)
	f.Add(uint16(core.KindGiftWrap), pubKey[:], strings.Repeat("\n", 132), false)
	f.Add(uint16(core.KindGiftWrap), pubKey[:], strings.Repeat("A", 132), false)
	f.Add(uint16(core.KindMessage), []byte{}, "", false)
	f.Add(uint16(core.KindGiftWrap), []byte{}, inner.String(), true)
	f.Add(uint16(core.KindEphemeralGiftWrap), []byte{}, `{"id":"","tags":[[],["p"]],"sig":null}`, true)
	f.Add(uint16(core.KindEphemeralGiftWrap), []byte{}, `[{"kind":-1}]`, true)

	f.Fuzz(func(t *testing.T, kind uint16, pubKey []byte, content string, sealed bool) {
		wrap := nostr.Event{Content: content, Tags: nostr.Tags{{"p", recipientKey.Public().Hex()}}}
		copy(wrap.PubKey[:], pubKey)
		if sealed && content != "" {
			wrap = seal(t, content)
		}
		wrap.Kind = nostr.Kind(kind)

		got, err := Unwrap(t.Context(), wrap, newKeyer(t, recipientKey))
		if err == nil && (got.Kind != core.KindMessage || !got.CheckID() || !got.VerifySignature()) {
			t.Errorf("Unwrap returned an event that is not a signed message: %v", got)
		}
	})
}
