package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

var testConfig = config{relay: "ws://test", name: "Test server", about: "A server for tests"}

// TestMain lets the test binary stand in for the real command, so that a test can
// start it as another process.
func TestMain(m *testing.M) {
	if os.Getenv("TEST_RUN_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func connect(t *testing.T, clientTransport mcp.Transport) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return session
}

// checkServer uses everything that the example server offers.
func checkServer(t *testing.T, session *mcp.ClientSession) {
	t.Helper()
	ctx := t.Context()
	if info := session.InitializeResult().ServerInfo; info == nil || info.Name != testConfig.name {
		t.Errorf("server info = %+v, want the name %q", info, testConfig.name)
	}

	calls := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"echo", map[string]any{"message": "hi ⚡"}, "hi ⚡"},
		{"add", map[string]any{"a": 2, "b": 3}, "5"},
		{"add", map[string]any{"a": 2, "b": -3.5}, "-1.5"},
		{"add", map[string]any{"a": 1e21, "b": 0}, "1000000000000000000000"},
	}
	for _, call := range calls {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: call.tool, Arguments: call.args})
		if err != nil {
			t.Errorf("CallTool %s: %v", call.tool, err)
			continue
		}
		if result.IsError || len(result.Content) != 1 || result.Content[0].(*mcp.TextContent).Text != call.want {
			t.Errorf("%s(%v) = %+v, want %q", call.tool, call.args, result, call.want)
		}
	}

	resources, err := session.ListResources(ctx, nil)
	if err != nil || len(resources.Resources) != 1 || resources.Resources[0].URI != aboutURI {
		t.Errorf("ListResources = %+v, %v, want only %s", resources, err, aboutURI)
	}
	resource, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: aboutURI})
	if err != nil || len(resource.Contents) != 1 || resource.Contents[0].Text != testConfig.about {
		t.Errorf("ReadResource = %+v, %v, want %q", resource, err, testConfig.about)
	}

	prompts, err := session.ListPrompts(ctx, nil)
	if err != nil || len(prompts.Prompts) != 1 || prompts.Prompts[0].Name != "greet" {
		t.Errorf("ListPrompts = %+v, %v, want only greet", prompts, err)
	}
	prompt, err := session.GetPrompt(ctx, &mcp.GetPromptParams{Name: "greet", Arguments: map[string]string{"name": "Ada"}})
	if err != nil || len(prompt.Messages) != 1 || !strings.Contains(prompt.Messages[0].Content.(*mcp.TextContent).Text, "Ada") {
		t.Errorf("GetPrompt = %+v, %v, want one message about Ada", prompt, err)
	}
	if _, err := session.GetPrompt(ctx, &mcp.GetPromptParams{Name: "greet"}); err == nil {
		t.Error("GetPrompt without the name returned no error")
	}
}

func TestServeOverRelay(t *testing.T) {
	for _, mode := range []core.EncryptionMode{core.EncryptionRequired, core.EncryptionDisabled} {
		t.Run("client encryption "+mode.String(), func(t *testing.T) { testServeOverRelay(t, mode) })
	}
}

func testServeOverRelay(t *testing.T, clientMode core.EncryptionMode) {
	synctest.Test(t, func(t *testing.T) {
		keys := signer.Generate()
		cfg := testConfig
		cfg.key = keys.Nsec
		pool := memrelay.New()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		output, input := io.Pipe()
		done := make(chan error, 1)
		go func() { done <- serve(ctx, cfg, pool, input) }()
		lines := bufio.NewScanner(output)
		for _, want := range []string{"npub: " + keys.Npub, "hex:  " + keys.PubKeyHex} {
			if !lines.Scan() || lines.Text() != want {
				t.Errorf("printed %q, want %q", lines.Text(), want)
			}
		}
		synctest.Wait() // until the server has subscribed

		clientKey, err := signer.New(ctx, signer.Generate().SecretHex, nil)
		if err != nil {
			t.Fatalf("signer.New: %v", err)
		}
		serverKey, err := nostr.PubKeyFromHex(keys.PubKeyHex)
		if err != nil {
			t.Fatalf("PubKeyFromHex: %v", err)
		}
		clientTransport, err := transport.NewClientTransport(transport.ClientOptions{
			Signer:       clientKey,
			Pool:         pool,
			Relays:       []string{cfg.relay},
			ServerPubKey: serverKey,
			Encryption:   clientMode,
			Logger:       slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatalf("NewClientTransport: %v", err)
		}
		session := connect(t, clientTransport)
		checkServer(t, session)
		session.Close()

		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
}

// With -announce, the relay gets the server and its tools, and the request to delete them
// when the server stops.
func TestServeAnnounces(t *testing.T) {
	for _, announce := range []bool{true, false} {
		t.Run("announce "+strconv.FormatBool(announce), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				keys := signer.Generate()
				author, err := nostr.PubKeyFromHex(keys.PubKeyHex)
				if err != nil {
					t.Fatalf("PubKeyFromHex: %v", err)
				}
				cfg := testConfig
				cfg.key = keys.SecretHex
				cfg.announce = announce
				pool := memrelay.New()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- serve(ctx, cfg, pool, io.Discard) }()
				synctest.Wait()

				server := stored(t, pool, author, core.KindServerAnnouncement)
				tools := stored(t, pool, author, core.KindToolsList)
				if announce {
					if len(server) != 1 || !strings.Contains(server[0], `"name":"Test server"`) {
						t.Errorf("the relay has the announcements %q, want one of Test server", server)
					}
					if len(tools) != 1 || !strings.Contains(tools[0], `"name":"echo"`) || !strings.Contains(tools[0], `"name":"add"`) {
						t.Errorf("the relay has the tool lists %q, want one with echo and add", tools)
					}
				} else if len(server) != 0 || len(tools) != 0 {
					t.Errorf("the relay has %q and %q, want nothing", server, tools)
				}

				cancel()
				if err := <-done; err != nil {
					t.Errorf("serve: %v", err)
				}
				if deletions := stored(t, pool, author, core.KindDeletion); (len(deletions) > 0) != announce {
					t.Errorf("stopping sent %d deletions, want some only with -announce", len(deletions))
				}
			})
		})
	}
}

// stored returns the contents of the events by author of the given kind that the relay has.
func stored(t *testing.T, pool *memrelay.Pool, author nostr.PubKey, kind nostr.Kind) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events, err := pool.Subscribe(ctx, []string{testConfig.relay}, nostr.Filter{Kinds: []nostr.Kind{kind}, Authors: []nostr.PubKey{author}})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	var contents []string
	for {
		select {
		case evt := <-events:
			contents = append(contents, evt.Content)
		case <-time.After(time.Second):
			return contents
		}
	}
}

func TestServeChecksConfig(t *testing.T) {
	const badKey = "nsec1notakey"
	tests := []struct {
		name    string
		change  func(*config)
		wantErr string
	}{
		{"no relay", func(c *config) { c.relay = "" }, "no relay"},
		{"no key", func(c *config) { c.key = "" }, "no secret key"},
		{"invalid key", func(c *config) { c.key = badKey }, "not a secret key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testConfig
			cfg.key = signer.Generate().SecretHex
			tt.change(&cfg)
			err := serve(t.Context(), cfg, memrelay.New(), io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one that mentions %q", err, tt.wantErr)
			}
			if strings.Contains(err.Error(), badKey) {
				t.Errorf("the error shows the key: %v", err)
			}
		})
	}
}

// The real command with -stdio, as another process and without a key or a relay.
func TestStdio(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-stdio", "-name", testConfig.name, "-about", testConfig.about)
	cmd.Env = append(os.Environ(), "TEST_RUN_MAIN=1", "CVM_SERVER_SK=", "CVM_RELAY=")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	session := connect(t, &mcp.CommandTransport{Command: cmd})
	checkServer(t, session)
	if err := session.Close(); err != nil { // closes stdin and waits for the exit code
		t.Errorf("the server did not exit cleanly: %v", err)
	}
	if stderr.Len() > 0 {
		t.Errorf("the server wrote to stderr: %s", stderr.String())
	}
}
