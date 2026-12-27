//go:build interop

package interop

import (
	"slices"
	"testing"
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

// checkTSClient runs the TypeScript client against our server. It checks everything
// that the client got, the name that the server saw, and in which form the messages
// went over the relay.
func checkTSClient(t *testing.T, s settings, wantName string, env ...string) {
	t.Helper()
	server, callers, wire := startGoServer(t, s)
	got := runTSClient(t, server, s, env...)
	if want := []string{"add", "echo"}; !slices.Equal(got.Tools, want) {
		t.Errorf("tools = %v, want %v", got.Tools, want)
	}
	if want := "hello from TypeScript"; got.Echo != want {
		t.Errorf("echo = %q, want %q", got.Echo, want)
	}
	if got.Add != "5" {
		t.Errorf("add = %q, want 5", got.Add)
	}
	if name := <-callers; name != wantName {
		t.Errorf("the server saw the client %q, want %q", name, wantName)
	}

	sent, received := wire.kinds()
	checkKinds(t, s, received, sent)
}
