//go:build interop

package interop

import (
	"slices"
	"testing"

	"fiatjaf.com/nostr"
)

func TestTSClientToGoServer_Plain(t *testing.T) {
	server, callers := startGoServer(t)
	checkTSClient(t, server)
	if got := <-callers; got != "ts-interop-client" {
		t.Errorf("the server saw the client %q, want the name from the handshake", got)
	}
}

// A stateless client answers initialize itself, so the server gets no handshake.
func TestTSClientToGoServer_Stateless(t *testing.T) {
	server, callers := startGoServer(t)
	checkTSClient(t, server, "CVM_STATELESS=1")
	if got := <-callers; got != "contextvm-stateless-client" {
		t.Errorf("the server saw the client %q, want the name for clients without a handshake", got)
	}
}

// checkTSClient runs the TypeScript client and checks everything it got.
func checkTSClient(t *testing.T, server nostr.PubKey, env ...string) {
	t.Helper()
	got := runTSClient(t, server, env...)
	if want := []string{"add", "echo"}; !slices.Equal(got.Tools, want) {
		t.Errorf("tools = %v, want %v", got.Tools, want)
	}
	if want := "hello from TypeScript"; got.Echo != want {
		t.Errorf("echo = %q, want %q", got.Echo, want)
	}
	if got.Add != "5" {
		t.Errorf("add = %q, want 5", got.Add)
	}
}
