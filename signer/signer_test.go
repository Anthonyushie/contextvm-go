package signer

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"

	"github.com/Anthonyushie/contextvm-go/core"
)

// The public example key from NIP-19.
const (
	exampleHex    = "67dea2ed018072d675f5415ecfaed7d2597555e202d85b3d65ea4e58d2d92ffa"
	exampleNsec   = "nsec1vl029mgpspedva04g90vltkh6fvh240zqtv9k0t9af8935ke9laqsnlfe5"
	examplePubKey = "7e7e9c42a91bfef19fa929e5fda1b72e0ebc1a4c1141673e2794234d86addf4e"
	exampleNpub   = "npub10elfcs4fr0l0r8af98jlmgdh9c8tcxjvz9qkw038js35mp4dma8qzvjptg"
)

func pubKeyOf(t *testing.T, k nostr.Keyer) string {
	t.Helper()
	pubKey, err := k.GetPublicKey(t.Context())
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}
	return pubKey.Hex()
}

func TestNewAcceptsHexAndNsec(t *testing.T) {
	generated := Generate()
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "hex", input: exampleHex, want: examplePubKey},
		{name: "nsec", input: exampleNsec, want: examplePubKey},
		{name: "upper case hex", input: strings.ToUpper(exampleHex), want: examplePubKey},
		{name: "hex with a line break", input: exampleHex + "\r\n", want: examplePubKey},
		{name: "nsec with spaces", input: " " + exampleNsec + " ", want: examplePubKey},
		{name: "generated hex", input: generated.SecretHex, want: generated.PubKeyHex},
		{name: "generated nsec", input: generated.Nsec, want: generated.PubKeyHex},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k, err := New(t.Context(), tt.input, nil)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if got := pubKeyOf(t, k); got != tt.want {
				t.Errorf("public key = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestNewRejectsBadInput(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{name: "empty", input: ""},
		{name: "short hex", input: exampleHex[:63]},
		{name: "very short hex", input: "1"},
		{name: "long hex", input: exampleHex + "00"},
		{name: "not hex", input: "zz" + exampleHex[2:]},
		{name: "hex with 0x", input: "0x" + exampleHex},
		{name: "all zeros", input: strings.Repeat("0", 64)},
		{name: "nsec with a typo", input: exampleNsec[:20] + "q" + exampleNsec[21:]},
		{name: "nsec cut short", input: exampleNsec[:40]},
		{name: "nsec of all zeros", input: nip19.EncodeNsec([32]byte{})},
		{name: "nsec with a dot", input: exampleNsec + ".example"},
		{name: "npub", input: exampleNpub},
		{name: "ncryptsec", input: "ncryptsec1abc"},
		{name: "address", input: "alice@example.com"},
		{name: "bunker without a public key", input: "bunker://nothex?relay=ws://localhost:1&secret=hidden"},
		{name: "bunker without a relay", input: "bunker://" + examplePubKey + "?secret=hidden"},
		{name: "bunker with bad escapes", input: "bunker://%zz?relay=ws://localhost:1&secret=hidden"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k, err := New(t.Context(), tt.input, nil)
			if err == nil {
				t.Fatalf("got no error and the public key %s", pubKeyOf(t, k))
			}
			if (len(tt.input) > 1 && strings.Contains(err.Error(), tt.input)) || strings.Contains(err.Error(), "hidden") {
				t.Errorf("the error shows the secret input: %v", err)
			}
		})
	}
}

func TestFromEnv(t *testing.T) {
	const name = "CVM_TEST_KEY"
	tests := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "hex", value: exampleHex},
		{name: "nsec", value: exampleNsec},
		{name: "not set", value: "", wantErr: true},
		{name: "bad key", value: exampleHex[:63], wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(name, tt.value)
			k, err := FromEnv(t.Context(), name, nil)
			if tt.wantErr {
				if err == nil {
					t.Fatal("got no error")
				}
				if !strings.Contains(err.Error(), name) {
					t.Errorf("the error does not name the variable: %v", err)
				}
				if tt.value != "" && strings.Contains(err.Error(), tt.value) {
					t.Errorf("the error shows the secret value: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("FromEnv: %v", err)
			}
			if got := pubKeyOf(t, k); got != examplePubKey {
				t.Errorf("public key = %s, want %s", got, examplePubKey)
			}
		})
	}
}

func TestGenerate(t *testing.T) {
	keys := Generate()
	if keys == Generate() {
		t.Fatal("two calls returned the same keys")
	}
	tests := []struct {
		name       string
		bech32     string
		wantPrefix string
		wantHex    string
	}{
		{name: "nsec", bech32: keys.Nsec, wantPrefix: "nsec", wantHex: keys.SecretHex},
		{name: "npub", bech32: keys.Npub, wantPrefix: "npub", wantHex: keys.PubKeyHex},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prefix, value, err := nip19.Decode(tt.bech32)
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			decoded, ok := value.(interface{ Hex() string })
			if !ok || prefix != tt.wantPrefix || decoded.Hex() != tt.wantHex {
				t.Errorf("the %s and hex forms are not the same key", tt.name)
			}
		})
	}
}

func TestSign(t *testing.T) {
	k, err := New(t.Context(), exampleHex, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tests := []struct {
		name     string
		template core.EventTemplate
	}{
		{name: "message", template: core.NewMessageTemplate(examplePubKey, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, []string{core.TagSupportEncryption})},
		{name: "no tags", template: core.EventTemplate{Kind: core.KindProfile, CreatedAt: 1, Content: "{}"}},
		{name: "text that needs escaping", template: core.EventTemplate{Kind: core.KindMessage, CreatedAt: 1, Tags: [][]string{{"name", "a \"b\"\n"}}, Content: "é 🚀 <&>\u2028\t"}},
		{name: "highest kind", template: core.EventTemplate{Kind: 65535, CreatedAt: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			evt, err := Sign(t.Context(), k, tt.template)
			if err != nil {
				t.Fatalf("Sign: %v", err)
			}
			checkSigned(t, evt, tt.template, examplePubKey)
		})
	}
}

// checkSigned fails unless evt is template with a valid signature by pubKey.
func checkSigned(t *testing.T, evt nostr.Event, template core.EventTemplate, pubKey string) {
	t.Helper()
	if !evt.CheckID() || !evt.VerifySignature() {
		t.Error("the id or signature is wrong")
	}
	if evt.PubKey.Hex() != pubKey {
		t.Errorf("signed by %s, want %s", evt.PubKey.Hex(), pubKey)
	}
	if int(evt.Kind) != template.Kind || int64(evt.CreatedAt) != template.CreatedAt || evt.Content != template.Content {
		t.Errorf("got event %v, want the values of %+v", evt, template)
	}
	if len(evt.Tags) != len(template.Tags) {
		t.Fatalf("got tags %v, want %v", evt.Tags, template.Tags)
	}
	for i, tag := range evt.Tags {
		if !reflect.DeepEqual([]string(tag), template.Tags[i]) {
			t.Errorf("tag %d = %v, want %v", i, tag, template.Tags[i])
		}
	}
}

func TestSignDoesNotShareTags(t *testing.T) {
	k, err := New(t.Context(), exampleHex, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	template := core.NewMessageTemplate(examplePubKey, "hi")
	evt, err := Sign(t.Context(), k, template)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	template.Tags[0][1] = "changed"
	if !evt.CheckID() {
		t.Error("changing the template changed the signed event")
	}
}

// brokenKeyer is a Keyer that cannot sign.
type brokenKeyer struct{ nostr.Keyer }

var errBroken = errors.New("broken")

func (brokenKeyer) SignEvent(context.Context, *nostr.Event) error { return errBroken }

func TestSignErrors(t *testing.T) {
	k, err := New(t.Context(), exampleHex, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tests := []struct {
		name  string
		keyer nostr.Keyer
		kind  int
		want  error // nil accepts any error
	}{
		{name: "negative kind", keyer: k, kind: -1},
		{name: "kind too high", keyer: k, kind: 65536},
		{name: "keyer fails", keyer: brokenKeyer{}, kind: core.KindMessage, want: errBroken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			evt, err := Sign(t.Context(), tt.keyer, core.EventTemplate{Kind: tt.kind})
			if err == nil {
				t.Fatalf("got no error and the event %v", evt)
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestBunker uses the remote signer in CVM_BUNKER, a bunker:// url. You may have
// to approve the connection in the signer app.
func TestBunker(t *testing.T) {
	if os.Getenv("CVM_BUNKER") == "" {
		t.Skip("CVM_BUNKER is not set")
	}
	k, err := FromEnv(t.Context(), "CVM_BUNKER", nil)
	if err != nil {
		t.Fatalf("FromEnv: %v", err)
	}
	pubKey := pubKeyOf(t, k)
	template := core.NewMessageTemplate(pubKey, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	evt, err := Sign(t.Context(), k, template)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	checkSigned(t, evt, template, pubKey)
}
