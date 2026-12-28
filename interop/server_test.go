//go:build interop

package interop

import (
	"slices"
	"testing"

	"fiatjaf.com/nostr/nip19"

	"github.com/Anthonyushie/contextvm-go/discovery"
	"github.com/Anthonyushie/contextvm-go/relay"
)

const (
	fromHandshake = "ts-interop-client"          // the name that ts/client.mjs sends
	noHandshake   = "contextvm-stateless-client" // our name for a client without a handshake
)

func TestTSClientToGoServer_Plain(t *testing.T) {
	checkTSClient(t, plaintext(), fromHandshake)
}

func TestTSClientToGoServer_Encrypted(t *testing.T) {
	for _, s := range encrypted() {
		t.Run(s.wrap.String(), func(t *testing.T) { checkTSClient(t, s, fromHandshake) })
	}
}

// A stateless client answers initialize itself, so the server gets no handshake.
func TestTSClientToGoServer_Stateless(t *testing.T) {
	checkTSClient(t, plaintext(), noHandshake, "CVM_STATELESS=1")
}

// The client knows only our npub and a relay to ask for our relay list (kind 10002).
//
// Both urls lead to the same relay, but the client gets only the first one. It would also
// use that one if it found no list. So the second one shows that it read our list.
func TestTSClientToGoServer_RelayList(t *testing.T) {
	const discoveryURL, listedURL = relayURL, "ws://127.0.0.1:3334"
	s := plaintext()
	server := startGoServer(t, s, listedURL)
	pool := relay.NewNostrPool()
	defer pool.Close()
	if err := discovery.PublishRelayList(t.Context(), server.key, pool, []string{listedURL}, []string{discoveryURL}); err != nil {
		t.Fatalf("PublishRelayList: %v", err)
	}

	got := runTSClient(t, nip19.EncodeNpub(server.pubKey), s, "CVM_RELAY=", "CVM_DISCOVERY_RELAY="+discoveryURL)
	checkTSResult(t, server, got, s, fromHandshake)
	if want := []string{listedURL}; !slices.Equal(got.Relays, want) {
		t.Errorf("the client used the relays %v, want %v from our relay list", got.Relays, want)
	}
}

// checkTSClient runs the TypeScript client against our server and checks the result.
func checkTSClient(t *testing.T, s settings, wantName string, env ...string) {
	t.Helper()
	server := startGoServer(t, s, relayURL)
	got := runTSClient(t, server.pubKey.Hex(), s, env...)
	checkTSResult(t, server, got, s, wantName)
}

// checkTSResult checks everything that the TypeScript client got, the name that the
// server saw, and in which form the messages went over the relay.
func checkTSResult(t *testing.T, server goServer, got tsClientResult, s settings, wantName string) {
	t.Helper()
	if want := []string{"add", "echo"}; !slices.Equal(got.Tools, want) {
		t.Errorf("tools = %v, want %v", got.Tools, want)
	}
	if want := "hello from TypeScript"; got.Echo != want {
		t.Errorf("echo = %q, want %q", got.Echo, want)
	}
	if got.Add != "5" {
		t.Errorf("add = %q, want 5", got.Add)
	}
	if name := <-server.callers; name != wantName {
		t.Errorf("the server saw the client %q, want %q", name, wantName)
	}

	sent, received := server.wire.kinds()
	checkKinds(t, s, received, sent)
}
