//go:build interop

package interop

import (
	"context"
	"testing"
)

// directions are the two ways to combine the SDKs. Each check starts its own TypeScript
// process, and both sides get new keys.
func directions() []direction {
	return []direction{
		{"Go client to TS server", checkGoClient},
		{"TS client to Go server", checkTSClient},
	}
}

type direction struct {
	name  string
	check func(ctx context.Context, t *testing.T, s settings, stateless bool)
}

// TestInterop checks that both SDKs understand each other in every form, in both directions.
func TestInterop(t *testing.T) {
	forms := []struct {
		name      string
		settings  settings
		stateless bool
	}{
		{name: "plain with handshake", settings: plaintext()},
		{name: "plain stateless", settings: plaintext(), stateless: true},
		{name: "encrypted 1059", settings: encrypted1059()},
		{name: "encrypted 21059", settings: encrypted21059()},
	}
	for _, direction := range directions() {
		for _, form := range forms {
			t.Run(direction.name+"/"+form.name, func(t *testing.T) {
				direction.check(caseContext(t), t, form.settings, form.stateless)
			})
		}
	}
}

// Without any settings, the client starts with kind 1059. It changes to 21059 when it knows
// that the server supports it.
func TestInterop_Defaults(t *testing.T) {
	for _, direction := range directions() {
		t.Run(direction.name, func(t *testing.T) {
			direction.check(caseContext(t), t, defaults(), false)
		})
	}
}
