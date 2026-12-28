//go:build interop

package interop

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/signer"
)

// TestCLI lets cvm-go and cvmi talk to each other. Both get the same arguments, because our
// flags have the same names as those of cvmi.
func TestCLI(t *testing.T) {
	cvmGo := []string{buildCLI(t)}
	cvmi := []string{"node", "ts/node_modules/cvmi/bin/cli.mjs"}
	tests := []struct {
		name           string
		client, server []string
	}{
		{name: "cvm-go call to cvmi serve", client: cvmGo, server: cvmi},
		{name: "cvmi call to cvm-go serve", client: cvmi, server: cvmGo},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := caseContext(t)
			server := startCLIServer(ctx, t, tt.server)
			// One key for all calls, so that cvm-go serve starts only one process for them.
			key := signer.Generate().SecretHex
			call := func(args ...string) string {
				t.Helper()
				return runCLICall(ctx, t, tt.client, server, key, args...)
			}

			if got := call(); !strings.Contains(got, "echo") || !strings.Contains(got, "add") {
				t.Errorf("call without a tool printed %q, want the tools echo and add", got)
			}
			if got, want := call("echo", "message=hello there"), "hello there\n"; got != want {
				t.Errorf("echo printed %q, want %q", got, want)
			}
			if got, want := call("add", "a=2", "b=3.5"), "5.5\n"; got != want {
				t.Errorf("add printed %q, want %q", got, want)
			}
		})
	}
}

// buildCLI builds cvm-go and returns its path.
func buildCLI(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// With a folder after -o, go build chooses the name: cvm-go, or cvm-go.exe on Windows.
	output, err := exec.CommandContext(t.Context(), "go", "build", "-o", dir, "../cmd/cvm-go").CombinedOutput()
	if err != nil {
		t.Fatalf("building cvm-go: %v\n%s", err, output)
	}
	return filepath.Join(dir, "cvm-go")
}

// cliCommand returns the command that runs program with args. It is killed when ctx ends.
func cliCommand(ctx context.Context, program []string, args ...string) *exec.Cmd {
	all := slices.Concat(program, args)
	cmd := exec.CommandContext(ctx, all[0], all[1:]...)
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// startCLIServer runs program's serve command with a new key and ts/server.mjs, until the test
// ends. It returns the server's public key once the server has answered a request.
func startCLIServer(ctx context.Context, t *testing.T, program []string) nostr.PubKey {
	t.Helper()
	requireRelay(t)
	keys := signer.Generate()
	cmd := cliCommand(ctx, program, "serve", "--relays", relayURL, "--private-key", keys.SecretHex,
		"--", "node", "ts/server.mjs", "--stdio")
	output := t.Output()
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting %s: %v", program, err)
	}
	running, stopped := context.WithCancelCause(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		stopped(fmt.Errorf("it stopped: %v", cmd.Wait()))
	}()
	t.Cleanup(func() { <-ended }) // ctx has ended by now, which stops the server

	pubKey := pubKeyOf(t, keys)
	waitForAnswer(running, t, pubKey)
	return pubKey
}

// waitForAnswer returns once server has answered a request. The commands do not say when they
// can receive requests, and the relay does not store one that comes too early. So this sends
// a new request until there is an answer.
func waitForAnswer(ctx context.Context, t *testing.T, server nostr.PubKey) {
	t.Helper()
	const answerTimeout = 2 * time.Second
	session, _, _ := connectGoClient(ctx, t, server, defaults(), true)
	for {
		attempt, cancel := context.WithTimeout(ctx, answerTimeout)
		_, err := session.ListTools(attempt, nil)
		cancel()
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			t.Fatalf("the server did not answer: %v; the last error is: %v", context.Cause(ctx), err)
		}
		if attempt.Err() == nil {
			t.Fatalf("the server answered with an error: %v", err)
		}
	}
}

// runCLICall runs program's call command with the secret key, and returns what it prints. The
// args are the tool and its arguments.
func runCLICall(ctx context.Context, t *testing.T, program []string, server nostr.PubKey, key string, args ...string) string {
	t.Helper()
	flags := []string{"--relays", relayURL, "--private-key", key}
	cmd := cliCommand(ctx, program, slices.Concat([]string{"call", server.Hex()}, args, flags)...)
	cmd.Stderr = t.Output()
	stdout, err := cmd.Output()
	if ctx.Err() != nil {
		t.Fatalf("%s call did not finish in time: %v", program, ctx.Err())
	}
	if err != nil {
		t.Fatalf("%s call %v: %v", program, args, err)
	}
	return string(stdout)
}
