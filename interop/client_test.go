//go:build interop

package interop

import (
	"slices"
	"testing"

	"github.com/Anthonyushie/contextvm-go/core"
)

func TestGoClientToTSServer_Plain(t *testing.T) {
	checkGoClient(t, plaintext(), false)
}

// Without the handshake, the server gets only the requests of the test.
func TestGoClientToTSServer_Stateless(t *testing.T) {
	checkGoClient(t, plaintext(), true)
}

func TestGoClientToTSServer_Encrypted(t *testing.T) {
	for _, s := range encrypted() {
		t.Run(s.wrap.String(), func(t *testing.T) { checkGoClient(t, s, false) })
	}
}

// checkGoClient uses everything on the TypeScript server, and checks in which form the
// messages went over the relay.
func checkGoClient(t *testing.T, s settings, stateless bool) {
	t.Helper()
	session, clientTransport, wire := connectGoClient(t, startTSServer(t, s), s, stateless)

	wantName := "ts-interop-server"
	handshake := 3 // server/discover, initialize and notifications/initialized
	if stateless {
		wantName = "Emulated-Stateless-Server"
		handshake = 0
	}
	if got := session.InitializeResult().ServerInfo.Name; got != wantName {
		t.Errorf("server name in the MCP session = %q, want %q", got, wantName)
	}
	if sent, _ := wire.kinds(); len(sent) != handshake {
		t.Errorf("connecting sent %d events, want %d", len(sent), handshake)
	}

	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var tools []string
	for _, tool := range list.Tools {
		tools = append(tools, tool.Name)
	}
	if want := []string{"echo", "add"}; !slices.Equal(tools, want) {
		t.Errorf("tools = %v, want %v", tools, want)
	}

	message := `Hello from Go: "quotes", ünïcödé, 日本 and ⚡`
	if got := callTool(t, session, "echo", map[string]any{"message": message}); got != message {
		t.Errorf("echo = %q, want %q", got, message)
	}
	if got := callTool(t, session, "add", map[string]any{"a": 2, "b": 3.5}); got != "5.5" {
		t.Errorf("add = %q, want 5.5", got)
	}

	// The server says this in the tags of its first message.
	info, capabilities := clientTransport.ServerInfo()
	if info.Name != "ts-interop-server" {
		t.Errorf("server name in the tags = %q, want ts-interop-server", info.Name)
	}
	if want := s.mode != core.EncryptionDisabled; capabilities.Encryption != want {
		t.Errorf("the server supports encryption = %v, want %v", capabilities.Encryption, want)
	}

	sent, received := wire.kinds()
	checkKinds(t, s, sent, received)
}
