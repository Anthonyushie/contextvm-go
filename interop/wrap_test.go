//go:build interop

package interop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/giftwrap"
	"github.com/Anthonyushie/contextvm-go/signer"
)

// Go wraps, TypeScript unwraps.
func TestGiftWrap_GoToTS(t *testing.T) {
	forEachWrap(t, func(t *testing.T, kind nostr.Kind, message nostr.Event, recipient signer.Keys) {
		wrap, err := giftwrap.Wrap(message, pubKeyOf(t, recipient), kind)
		if err != nil {
			t.Fatalf("Wrap: %v", err)
		}
		got := runWrapScript(t, map[string]any{"op": "unwrap", "wrap": wrap, "sk": recipient.SecretHex})
		checkSameEvent(t, got, message)
	})
}

// TypeScript wraps, Go unwraps.
func TestGiftWrap_TSToGo(t *testing.T) {
	forEachWrap(t, func(t *testing.T, kind nostr.Kind, message nostr.Event, recipient signer.Keys) {
		wrap := runWrapScript(t, map[string]any{"op": "wrap", "inner": message, "recipient": recipient.PubKeyHex, "kind": kind})
		if wrap.Kind != kind {
			t.Errorf("the wrap has kind %d, want %d", wrap.Kind, kind)
		}
		if want := (nostr.Tags{{"p", recipient.PubKeyHex}}); !reflect.DeepEqual(wrap.Tags, want) {
			t.Errorf("the wrap has the tags %v, want %v", wrap.Tags, want)
		}
		if !wrap.CheckID() || !wrap.VerifySignature() {
			t.Error("the wrap has a wrong id or signature")
		}
		key, err := signer.New(t.Context(), recipient.SecretHex, nil)
		if err != nil {
			t.Fatalf("signer.New: %v", err)
		}
		got, err := giftwrap.Unwrap(t.Context(), wrap, key)
		if err != nil {
			t.Fatalf("Unwrap: %v", err)
		}
		checkSameEvent(t, got, message)
	})
}

// forEachWrap calls test with messages for recipient, once for each gift wrap kind.
func forEachWrap(t *testing.T, test func(t *testing.T, kind nostr.Kind, message nostr.Event, recipient signer.Keys)) {
	messages := []struct{ name, content string }{
		{"short", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`},
		{"special characters", `{"jsonrpc":"2.0","id":"<&>","method":"say \"hi\"\n\u0001 ünïcödé 日本 ⚡"}`},
		{"70,000 bytes", `{"jsonrpc":"2.0","id":1,"result":"` + strings.Repeat("a", 70_000) + `"}`},
	}
	for _, kind := range []nostr.Kind{core.KindGiftWrap, core.KindEphemeralGiftWrap} {
		for _, message := range messages {
			t.Run(fmt.Sprintf("kind %d, %s", kind, message.name), func(t *testing.T) {
				sender, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
				if err != nil {
					t.Fatalf("signer.New: %v", err)
				}
				recipient := signer.Generate()
				template := core.NewMessageTemplate(recipient.PubKeyHex, message.content, []string{"name", `"ünï" ⚡`})
				evt, err := signer.Sign(t.Context(), sender, template)
				if err != nil {
					t.Fatalf("Sign: %v", err)
				}
				test(t, kind, evt, recipient)
			})
		}
	}
}

func pubKeyOf(t *testing.T, keys signer.Keys) nostr.PubKey {
	t.Helper()
	pubKey, err := nostr.PubKeyFromHex(keys.PubKeyHex)
	if err != nil {
		t.Fatalf("PubKeyFromHex: %v", err)
	}
	return pubKey
}

// checkSameEvent compares every field, so the signature is still good too.
func checkSameEvent(t *testing.T, got, want nostr.Event) {
	t.Helper()
	if got.ID != want.ID {
		t.Errorf("the inner id is %s, want %s", got.ID.Hex(), want.ID.Hex())
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("unwrapped %v, want %v", got, want)
	}
}

// runWrapScript runs ts/wrap.mjs with input and returns the event that it prints.
func runWrapScript(t *testing.T, input map[string]any) nostr.Event {
	t.Helper()
	stdin, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("encoding the input of ts/wrap.mjs: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "ts/wrap.mjs")
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Stderr = t.Output()
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("ts/wrap.mjs failed; it needs Node 22 or newer and `npm ci` in interop/ts: %v", err)
	}
	var evt nostr.Event
	if err := json.Unmarshal(output, &evt); err != nil {
		t.Fatalf("ts/wrap.mjs printed %q: %v", output, err)
	}
	return evt
}
