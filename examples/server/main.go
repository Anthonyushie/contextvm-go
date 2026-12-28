// Command server is a small MCP server with two tools, a resource and a prompt.
// It serves them over ContextVM and prints its public key:
//
//	go run ./examples/server -relay ws://localhost:3334
//
// The secret key comes from CVM_SERVER_SK or -key; run it with -h for all flags.
// Set CVM_DEBUG=1 to log every raw event sent and received.
//
// It accepts encrypted and plaintext requests, and answers each in the same way.
//
// With -announce it is a public server: the relay lists what it offers until you stop it
// with Ctrl+C. This finds it:
//
//	npx -y cvmi@0.4.1 discover --relays ws://localhost:3334
//
// With -stdio it serves the same things over stdin and stdout instead, like any
// local MCP server. It then needs no relay and no key.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"

	"fiatjaf.com/nostr/nip19"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

const aboutURI = "example://about"

// config holds the flags.
type config struct {
	relay    string
	key      string
	name     string
	about    string
	announce bool
	stdio    bool
}

func main() {
	// The values from the environment are not flag defaults, because -h prints
	// the defaults and one of them is a secret key.
	var cfg config
	flag.StringVar(&cfg.relay, "relay", "", "relay `url` (env CVM_RELAY)")
	flag.StringVar(&cfg.key, "key", "", "the server's secret `key`: hex, nsec or bunker url (env CVM_SERVER_SK)")
	flag.StringVar(&cfg.name, "name", "contextvm-go example server", "the server's `name`")
	flag.StringVar(&cfg.about, "about", "An example MCP server written in Go", "`text` that describes the server")
	flag.BoolVar(&cfg.announce, "announce", false, "make the server public: announce it on the relay")
	flag.BoolVar(&cfg.stdio, "stdio", false, "serve over stdin and stdout instead of a relay")
	flag.Parse()
	setFromEnv(&cfg.relay, "CVM_RELAY")
	setFromEnv(&cfg.key, "CVM_SERVER_SK")

	if os.Getenv("CVM_DEBUG") == "1" {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, cfg)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "server:", err)
		os.Exit(1)
	}
}

// setFromEnv sets an empty value from an environment variable.
func setFromEnv(value *string, name string) {
	if *value == "" {
		*value = os.Getenv(name)
	}
}

// run serves until ctx ends, or with -stdio until stdin closes.
func run(ctx context.Context, cfg config) error {
	if cfg.stdio {
		// Stdout belongs to the MCP messages here, so nothing else may be printed.
		err := newServer(cfg).Run(ctx, &mcp.StdioTransport{})
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	pool := relay.NewNostrPool()
	defer pool.Close()
	return serve(ctx, cfg, pool, os.Stdout)
}

// serve prints the server's public key to out and serves clients through pool.
func serve(ctx context.Context, cfg config, pool relay.Pool, out io.Writer) error {
	if cfg.relay == "" {
		return errors.New("no relay: set -relay or CVM_RELAY")
	}
	if cfg.key == "" {
		return errors.New("no secret key: set CVM_SERVER_SK or -key")
	}
	key, err := signer.New(ctx, cfg.key, nil)
	if err != nil {
		return err
	}
	pubKey, err := key.GetPublicKey(ctx)
	if err != nil {
		return fmt.Errorf("getting the public key: %w", err)
	}
	server, err := transport.NewServer(transport.ServerOptions{
		Signer:     key,
		Pool:       pool,
		Relays:     []string{cfg.relay},
		MCPServer:  newServer(cfg),
		Info:       transport.ServerInfo{Name: cfg.name, About: cfg.about},
		Encryption: core.EncryptionOptional,
		Announced:  cfg.announce,
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "npub:", nip19.EncodeNpub(pubKey))
	fmt.Fprintln(out, "hex: ", pubKey.Hex())
	return server.Run(ctx)
}

type echoInput struct {
	Message string `json:"message" jsonschema:"the text to return"`
}

type addInput struct {
	A float64 `json:"a" jsonschema:"the first number"`
	B float64 `json:"b" jsonschema:"the second number"`
}

// newServer returns the MCP server. It is the same for every way of serving it.
func newServer(cfg config) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: cfg.name, Version: "0.1.0"}, nil)

	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "Returns the message"},
		func(_ context.Context, _ *mcp.CallToolRequest, in echoInput) (*mcp.CallToolResult, any, error) {
			return textResult(in.Message), nil, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "add", Description: "Adds two numbers"},
		func(_ context.Context, _ *mcp.CallToolRequest, in addInput) (*mcp.CallToolResult, any, error) {
			return textResult(strconv.FormatFloat(in.A+in.B, 'f', -1, 64)), nil, nil
		})

	about := &mcp.Resource{Name: "about", URI: aboutURI, MIMEType: "text/plain", Description: "What this server is"}
	server.AddResource(about, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{URI: about.URI, MIMEType: about.MIMEType, Text: cfg.about}},
		}, nil
	})

	greet := &mcp.Prompt{
		Name:        "greet",
		Description: "Asks for a greeting",
		Arguments:   []*mcp.PromptArgument{{Name: "name", Description: "who to greet", Required: true}},
	}
	server.AddPrompt(greet, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		text := "Write a short, friendly greeting for " + req.Params.Arguments["name"] + "."
		return &mcp.GetPromptResult{
			Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: text}}},
		}, nil
	})
	return server
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}
