package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

var testURLs = []string{"ws://test"}

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string // both empty means that nothing is printed there
		wantStderr string
	}{
		{name: "no command", wantCode: 2, wantStderr: "Usage: cvm-go <command>"},
		{name: "unknown command", args: []string{"nope"}, wantCode: 2, wantStderr: `there is no command "nope"`},
		{name: "help", args: []string{"--help"}, wantStdout: "Usage: cvm-go <command>"},
		{name: "help of keygen", args: []string{"keygen", "-h"}, wantStdout: "Usage: cvm-go keygen"},
		{name: "help of serve", args: []string{"serve", "--help"}, wantStdout: "  --gift-wrap-mode mode\n"},
		{name: "help of use", args: []string{"use", "npub1x", "-h"}, wantStdout: "  --stateless\n"},
		{name: "help of call", args: []string{"call", "-h"}, wantStdout: "  --raw\n"},
		{name: "help of discover", args: []string{"discover", "-h"}, wantStdout: "  --relays urls\n"},
		{name: "wrong flag", args: []string{"call", "--nope"}, wantCode: 2, wantStderr: `Run "cvm-go call -h" for help.`},
		{name: "keygen with an argument", args: []string{"keygen", "x"}, wantCode: 2, wantStderr: "keygen takes no arguments"},
		{name: "failure", args: []string{"call", "npub1x"}, wantCode: 1, wantStderr: "cvm-go call: resolving relays: server is not a valid npub"},
		{name: "wrong key", args: []string{"use", "npub1x", "--private-key", "my-secret"}, wantCode: 1, wantStderr: "cvm-go use: loading key: not a secret key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr strings.Builder
			if code := run(t.Context(), tt.args, &stdout, &stderr); code != tt.wantCode {
				t.Errorf("exit code %d, want %d", code, tt.wantCode)
			}
			for _, output := range []struct{ name, got, want string }{
				{"stdout", stdout.String(), tt.wantStdout}, {"stderr", stderr.String(), tt.wantStderr},
			} {
				if !strings.Contains(output.got, output.want) || output.want == "" && output.got != "" {
					t.Errorf("%s has %q, want %q", output.name, output.got, output.want)
				}
				if strings.Contains(output.got, "my-secret") {
					t.Errorf("%s shows the secret key", output.name)
				}
			}
		})
	}
}

// The four lines of keygen belong to one key pair.
func TestKeygen(t *testing.T) {
	var stdout strings.Builder
	if err := keygen(nil, &stdout); err != nil {
		t.Fatalf("keygen: %v", err)
	}
	values := make(map[string]string)
	for line := range strings.Lines(stdout.String()) {
		name, value, _ := strings.Cut(line, ":")
		values[name] = strings.TrimSpace(value)
	}
	if len(values) != 4 {
		t.Fatalf("keygen printed %d values, want 4", len(values))
	}
	want, err := parsePubKey(values["npub"])
	if err != nil || want.Hex() != values["pubkey hex"] {
		t.Errorf("npub %s and pubkey hex %s are not the same key: %v", values["npub"], values["pubkey hex"], err)
	}
	for _, name := range []string{"secret hex", "nsec"} {
		key, err := signer.New(t.Context(), values[name], nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, err := key.GetPublicKey(t.Context()); err != nil || got != want {
			t.Errorf("%s does not belong to the public key (%v)", name, err)
		}
	}
}

// newMCPServer returns a server with tools, or with everything.
func newMCPServer(everything bool) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "test-software", Version: "1.0.0"}, nil)
	type input struct {
		Message string `json:"message"`
		Times   int    `json:"times,omitempty"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "Returns\nthe message"},
		func(_ context.Context, _ *mcp.CallToolRequest, in input) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Message}}}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "fail"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "it broke"}}, IsError: true}, nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "picture"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{MIMEType: "image/png", Data: []byte("png")}}}, nil, nil
		})
	if everything {
		server.AddResource(&mcp.Resource{Name: "about", URI: "test://about", Description: "About it"}, nil)
		server.AddResourceTemplate(&mcp.ResourceTemplate{Name: "file", URITemplate: "test://file/{name}"}, nil)
		server.AddPrompt(&mcp.Prompt{Name: "greet", Arguments: []*mcp.PromptArgument{{Name: "name", Required: true}, {Name: "tone"}}}, nil)
	}
	return server
}

// startServer runs a Go server on pool until the test ends, and returns its npub.
func startServer(t *testing.T, pool relay.Pool, opts transport.ServerOptions) string {
	t.Helper()
	keys := signer.Generate()
	key, err := signer.New(t.Context(), keys.SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	opts.Signer, opts.Pool, opts.Relays = key, pool, testURLs
	opts.NoRelayList, opts.Logger = true, slog.New(slog.DiscardHandler)
	server, err := transport.NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Run(t.Context()) }()
	t.Cleanup(func() {
		if err := <-done; err != nil {
			t.Errorf("the server's Run: %v", err)
		}
	})
	synctest.Wait() // until it has subscribed, and announced itself if it has to
	return keys.Npub
}

func TestCall(t *testing.T) {
	const everything = "My server\nIt has everything\n" +
		"tools:\n  echo message:string times?:integer: Returns the message\n  fail\n  picture\n" +
		"resources:\n  test://about: About it\n  test://file/{name}\n" +
		"prompts:\n  greet name tone?\n"
	tests := []struct {
		name      string
		args      []string // after the server
		onlyTools bool
		want      string
		wantErr   string
	}{
		{name: "list", want: everything},
		{name: "list, stateful", args: []string{"--stateful"}, want: everything},
		{name: "list with only tools", onlyTools: true, want: "My server\nIt has everything\ntools:\n  echo message:string times?:integer: Returns the message\n  fail\n  picture\n"},
		{name: "tool", args: []string{"echo", "message=<hi> & ⚡"}, want: "<hi> & ⚡\n"},
		{name: "tool, stateful", args: []string{"echo", "message=hi", "--stateful"}, want: "hi\n"},
		{name: "tool, plaintext", args: []string{"echo", "message=hi", "--encryption-mode", "disabled"}, want: "hi\n"},
		{name: "raw", args: []string{"echo", "message=<hi> & ⚡", "--raw"}, want: `{"content":[{"type":"text","text":"<hi> & ⚡"}]}` + "\n"},
		{name: "JSON where the tool wants text", args: []string{"echo", "message=5"}, want: "", wantErr: "echo"},
		{name: "quoted text", args: []string{"echo", `message="5"`}, want: "5\n"},
		{name: "content that is not text", args: []string{"picture"}, want: `{"type":"image","mimeType":"image/png","data":"cG5n"}` + "\n"},
		{name: "a tool that fails", args: []string{"fail"}, want: "it broke\n", wantErr: "fail reported an error"},
		{name: "a tool that fails, raw", args: []string{"fail", "--raw"}, want: `{"content":[{"type":"text","text":"it broke"}],"isError":true}` + "\n", wantErr: "fail reported an error"},
		{name: "unknown tool", args: []string{"nope"}, wantErr: "calling nope: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t.Setenv(keyEnv, "")
				pool := memrelay.New()
				npub := startServer(t, pool, transport.ServerOptions{
					MCPServer: newMCPServer(!tt.onlyTools), Info: core.ServerInfo{Name: "My server", About: "It has\n everything"},
				})
				cfg, err := parseCall(append([]string{npub, "--relays", testURLs[0]}, tt.args...))
				if err != nil {
					t.Fatalf("parseCall: %v", err)
				}
				var stdout strings.Builder
				err = call(t.Context(), cfg, pool, &stdout)
				if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Errorf("call returned %v, want %q", err, tt.wantErr)
				}
				if got := stdout.String(); got != tt.want && (tt.want != "" || tt.wantErr == "") {
					t.Errorf("call printed %q, want %q", got, tt.want)
				}
			})
		})
	}
}

// With --raw and no tool, the lists are JSON. Empty ones are [] and not null.
func TestCallRawList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		npub := startServer(t, pool, transport.ServerOptions{MCPServer: newMCPServer(false)})
		var stdout strings.Builder
		if err := call(t.Context(), callConfig{connection: connection{relays: testURLs}, server: npub, raw: true}, pool, &stdout); err != nil {
			t.Fatalf("call: %v", err)
		}
		var got map[string][]struct{ Name string }
		if err := json.Unmarshal([]byte(stdout.String()), &got); err != nil {
			t.Fatalf("the output is not JSON: %v", err)
		}
		if len(got["tools"]) != 3 || got["tools"][0].Name != "echo" {
			t.Errorf("tools = %v, want 3", got["tools"])
		}
		for _, name := range []string{"resources", "resourceTemplates", "prompts"} {
			if list, ok := got[name]; !ok || list == nil || len(list) != 0 {
				t.Errorf("%s = %v, want an empty list", name, list)
			}
		}
	})
}

func TestDiscover(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		discovered := func(raw bool) string {
			t.Helper()
			var stdout strings.Builder
			if err := discover(t.Context(), discoverConfig{relays: testURLs, raw: raw}, pool, &stdout); err != nil {
				t.Fatalf("discover: %v", err)
			}
			return stdout.String()
		}
		if got := discovered(false); got != "no announced servers\n" {
			t.Errorf("without servers, discover printed %q", got)
		}
		if got := discovered(true); got != "[]\n" {
			t.Errorf("without servers, discover --raw printed %q", got)
		}

		startServer(t, pool, transport.ServerOptions{MCPServer: newMCPServer(true), Info: core.ServerInfo{Name: "Private"}})
		named := startServer(t, pool, transport.ServerOptions{
			MCPServer: newMCPServer(true), Info: core.ServerInfo{Name: "My\x1b[31m server", About: "About it"}, Announced: true,
		})
		time.Sleep(time.Second) // so that the next one is newer
		unnamed := startServer(t, pool, transport.ServerOptions{MCPServer: newMCPServer(false), Announced: true, Encryption: core.EncryptionDisabled})
		time.Sleep(time.Second)
		stranger := publish(t, pool, core.KindServerAnnouncement, "not JSON")

		want := "NAME           TOOLS  NPUB\n" +
			"(no name)      ?      " + stranger + "\n" +
			"test-software  3      " + unnamed + "\n" +
			"My[31m server  3      " + named + "\n"
		if got := discovered(false); got != want {
			t.Errorf("discover printed\n%swant\n%s", got, want)
		}

		var servers []map[string]any
		if err := json.Unmarshal([]byte(discovered(true)), &servers); err != nil {
			t.Fatalf("the output is not JSON: %v", err)
		}
		if len(servers) != 3 {
			t.Fatalf("got %d servers, want 3", len(servers))
		}
		if _, ok := servers[0]["toolCount"]; ok || servers[0]["npub"] != stranger {
			t.Errorf("the server without a list of tools is %v", servers[0])
		}
		if servers[1]["supportsEncryption"] != false {
			t.Errorf("the server without encryption is %v", servers[1])
		}
		if s := servers[2]; s["about"] != "About it" || s["toolCount"] != 3.0 || s["supportsEncryption"] != true || s["npub"] != named {
			t.Errorf("the server with a name is %v", s)
		}
	})
}

// publish sends an event of a new key, and returns the key's npub.
func publish(t *testing.T, pool relay.Pool, kind int, content string) string {
	t.Helper()
	keys := signer.Generate()
	key, err := signer.New(t.Context(), keys.SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	evt, err := signer.Sign(t.Context(), key, core.EventTemplate{Kind: kind, Content: content, CreatedAt: int64(nostr.Now())})
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if err := pool.Publish(t.Context(), testURLs, evt); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	return keys.Npub
}
