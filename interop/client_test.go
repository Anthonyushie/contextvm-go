//go:build interop

package interop

import (
	"slices"
	"testing"
)

func TestGoClientToTSServer_Plain(t *testing.T) {
	checkGoClient(t, plaintext())
}

func TestGoClientToTSServer_Encrypted(t *testing.T) {
	for _, s := range encrypted() {
		t.Run(s.wrap.String(), func(t *testing.T) { checkGoClient(t, s) })
	}
}

// checkGoClient uses everything on the TypeScript server, and checks in which form the
// messages went over the relay.
func checkGoClient(t *testing.T, s settings) {
	t.Helper()
	session, wire := connectGoClient(t, startTSServer(t, s), s)

	if got := session.InitializeResult().ServerInfo.Name; got != "ts-interop-server" {
		t.Errorf("server name = %q, want ts-interop-server", got)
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

	sent, received := wire.kinds()
	checkKinds(t, s, sent, received)
}
