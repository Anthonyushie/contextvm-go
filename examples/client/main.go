// Command client connects to a ContextVM server, lists its tools and calls one:
//
//	go run ./examples/client -server npub1... -tool echo -args '{"message":"hello"}'
//
// Each flag that is not set is read from the environment instead; run it with -h
// for the names. Set CVM_DEBUG=1 to log every raw event sent and received.
//
// It encrypts everything it sends, so the server must support encryption.
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

// config holds the flags. Each field falls back to an environment variable.
type config struct {
	relay  string
	key    string
	server string
	tool   string
	args   string
}

func main() {
	// The values from the environment are not flag defaults, because -h prints
	// the defaults and one of them is a secret key.
	var cfg config
	flag.StringVar(&cfg.relay, "relay", "", "relay `url` (env CVM_RELAY, then the relays in an nprofile)")
	flag.StringVar(&cfg.key, "key", "", "your secret `key`: hex, nsec or bunker url (env CVM_CLIENT_SK)")
	flag.StringVar(&cfg.server, "server", "", "the server's public `key`: npub, nprofile or hex (env CVM_SERVER)")
	flag.StringVar(&cfg.tool, "tool", "", "`name` of the tool to call (env CVM_TOOL); without it, only list the tools")
	flag.StringVar(&cfg.args, "args", "", "arguments for the tool, a `JSON` object (env CVM_ARGS)")
	flag.Parse()
	setFromEnv(&cfg.relay, "CVM_RELAY")
	setFromEnv(&cfg.key, "CVM_CLIENT_SK")
	setFromEnv(&cfg.server, "CVM_SERVER")
	setFromEnv(&cfg.tool, "CVM_TOOL")
	setFromEnv(&cfg.args, "CVM_ARGS")

	if os.Getenv("CVM_DEBUG") == "1" {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, cfg)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "client:", err)
		os.Exit(1)
	}
}

// setFromEnv sets an empty value from an environment variable.
func setFromEnv(value *string, name string) {
	if *value == "" {
		*value = os.Getenv(name)
	}
}

func run(ctx context.Context, cfg config) error {
	server, err := parseServer(cfg.server)
	if err != nil {
		return err
	}
	toolArgs, err := parseArgs(cfg.args)
	if err != nil {
		return err
	}
	relays := server.Relays
	if cfg.relay != "" {
		relays = []string{cfg.relay}
	}
	if len(relays) == 0 {
		return errors.New("no relay: set -relay or CVM_RELAY")
	}
	if cfg.key == "" {
		return errors.New("no secret key: set CVM_CLIENT_SK or -key")
	}
	key, err := signer.New(ctx, cfg.key, nil)
	if err != nil {
		return err
	}

	pool := relay.NewNostrPool()
	defer pool.Close()
	clientTransport, err := transport.NewClientTransport(transport.ClientOptions{
		Signer:       key,
		Pool:         pool,
		Relays:       relays,
		ServerPubKey: server.PublicKey,
		Encryption:   core.EncryptionOptional,
	})
	if err != nil {
		return err
	}
	fmt.Println("connecting to", server.PublicKey.Hex(), "through", relays)
	client := mcp.NewClient(&mcp.Implementation{Name: "contextvm-go-example", Version: "0.1.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		return fmt.Errorf("connecting to the server: %w", err)
	}
	defer session.Close()

	info := session.InitializeResult()
	if info.ServerInfo != nil {
		fmt.Println("server:", info.ServerInfo.Name, info.ServerInfo.Version)
	}
	fmt.Println("MCP version:", info.ProtocolVersion)

	fmt.Println("tools:")
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("listing the tools: %w", err)
		}
		fmt.Printf("  %s: %s\n", tool.Name, tool.Description)
	}
	if cfg.tool == "" {
		return nil
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: cfg.tool, Arguments: toolArgs})
	if err != nil {
		return fmt.Errorf("calling %s: %w", cfg.tool, err)
	}
	fmt.Println("result:")
	if err := printContent(result.Content); err != nil {
		return err
	}
	if result.IsError {
		return fmt.Errorf("%s reported an error", cfg.tool)
	}
	return nil
}

// parseServer decodes the server's public key. An nprofile can also hold relays.
func parseServer(input string) (nostr.ProfilePointer, error) {
	var server nostr.ProfilePointer
	if input == "" {
		return server, errors.New("no server: set -server or CVM_SERVER")
	}
	prefix, value, err := nip19.Decode(input)
	if err == nil {
		switch value := value.(type) {
		case nostr.PubKey:
			server.PublicKey = value
			return server, nil
		case nostr.ProfilePointer:
			return value, nil
		default:
			return server, fmt.Errorf("the server must be an npub, nprofile or hex public key, got %s", prefix)
		}
	}
	// PubKeyFromHex accepts some text that is not hex, so check that first.
	_, err = hex.DecodeString(input)
	if err == nil {
		server.PublicKey, err = nostr.PubKeyFromHex(input)
	}
	if err != nil {
		return server, errors.New("the server is not a valid npub, nprofile or hex public key")
	}
	return server, nil
}

// parseArgs checks that input is a JSON object. Empty input means no arguments.
func parseArgs(input string) (map[string]json.RawMessage, error) {
	args := make(map[string]json.RawMessage)
	if input == "" {
		return args, nil
	}
	if err := json.Unmarshal([]byte(input), &args); err != nil {
		return nil, fmt.Errorf("the tool arguments are not a JSON object: %s: %w", input, err)
	}
	return args, nil
}

// printContent prints text as it is, and any other content as JSON.
func printContent(content []mcp.Content) error {
	for _, item := range content {
		if text, ok := item.(*mcp.TextContent); ok {
			fmt.Println(text.Text)
			continue
		}
		data, err := json.Marshal(item)
		if err != nil {
			return fmt.Errorf("printing the result: %w", err)
		}
		fmt.Println(string(data))
	}
	return nil
}
