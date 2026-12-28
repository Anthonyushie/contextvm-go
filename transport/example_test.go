package transport_test

import (
	"context"
	"fmt"
	"log"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

// The examples use memrelay, a relay in memory, so that they run without a network. A real
// program uses relay.NewNostrPool() and the url of a real relay.

type greetInput struct {
	Name string `json:"name"`
}

func greet(_ context.Context, _ *mcp.CallToolRequest, in greetInput) (*mcp.CallToolResult, any, error) {
	text := "Hello, " + in.Name + "!"
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
}

// An MCP client calls a tool of a server that it only knows by its public key.
func ExampleClientTransport() {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	pool := memrelay.New() // in a real program: relay.NewNostrPool()
	defer pool.Close()
	relays := []string{"wss://relay.example.com"}
	serverPubKey := startGreeter(ctx, pool, relays) // in a real program: nostr.PubKeyFromHex("...")

	key, err := signer.New(ctx, signer.Generate().SecretHex, nil)
	if err != nil {
		log.Fatal(err)
	}
	clientTransport, err := transport.NewClientTransport(transport.ClientOptions{
		Signer:       key,
		Pool:         pool,
		Relays:       relays,
		ServerPubKey: serverPubKey,
	})
	if err != nil {
		log.Fatal(err)
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "my-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer session.Close()

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "greet",
		Arguments: map[string]any{"name": "Ada"},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Content[0].(*mcp.TextContent).Text)

	// Output:
	// Hello, Ada!
}

// A server offers one tool to everyone who knows its public key, until ctx ends.
func ExampleServer() {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	pool := memrelay.New() // in a real program: relay.NewNostrPool()
	defer pool.Close()
	relays := []string{"wss://relay.example.com"}

	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "greeter", Version: "1.0.0"}, nil)
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "greet", Description: "Greets someone"}, greet)

	keys := signer.Generate() // a real program keeps its key, because clients know the server by it
	key, err := signer.New(ctx, keys.SecretHex, nil)
	if err != nil {
		log.Fatal(err)
	}
	server, err := transport.NewServer(transport.ServerOptions{
		Signer:    key,
		Pool:      pool,
		Relays:    relays,
		MCPServer: mcpServer,
		Info:      transport.ServerInfo{Name: "Greeter", About: "Greets everyone"},
	})
	if err != nil {
		log.Fatal(err)
	}
	stopped := make(chan error)
	go func() { stopped <- server.Run(ctx) }()

	fmt.Println(callGreet(ctx, pool, relays, keys.PubKeyHex))
	stop()
	fmt.Println("stopped with the error", <-stopped)

	// Output:
	// Hello, Grace!
	// stopped with the error <nil>
}

// startGreeter runs the server of ExampleServer until ctx ends.
func startGreeter(ctx context.Context, pool relay.Pool, relays []string) nostr.PubKey {
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "greeter", Version: "1.0.0"}, nil)
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "greet"}, greet)
	key, err := signer.New(ctx, signer.Generate().SecretHex, nil)
	if err != nil {
		log.Fatal(err)
	}
	server, err := transport.NewServer(transport.ServerOptions{Signer: key, Pool: pool, Relays: relays, MCPServer: mcpServer})
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		if err := server.Run(ctx); err != nil {
			log.Print(err)
		}
	}()
	pubKey, err := key.GetPublicKey(ctx)
	if err != nil {
		log.Fatal(err)
	}
	waitForServer(ctx, pool, relays, pubKey)
	return pubKey
}

// waitForServer waits until a server listens. Then it publishes its relay list.
func waitForServer(ctx context.Context, pool relay.Pool, relays []string, server nostr.PubKey) {
	lists, err := pool.Subscribe(ctx, relays, nostr.Filter{Kinds: []nostr.Kind{core.KindRelayList}, Authors: []nostr.PubKey{server}})
	if err != nil {
		log.Fatal(err)
	}
	<-lists
}

// callGreet is what ExampleClientTransport shows, in short.
func callGreet(ctx context.Context, pool relay.Pool, relays []string, server string) string {
	serverPubKey, err := nostr.PubKeyFromHex(server)
	if err != nil {
		log.Fatal(err)
	}
	waitForServer(ctx, pool, relays, serverPubKey)
	key, err := signer.New(ctx, signer.Generate().SecretHex, nil)
	if err != nil {
		log.Fatal(err)
	}
	clientTransport, err := transport.NewClientTransport(transport.ClientOptions{Signer: key, Pool: pool, Relays: relays, ServerPubKey: serverPubKey})
	if err != nil {
		log.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "my-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		log.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "greet", Arguments: map[string]any{"name": "Grace"}})
	if err != nil {
		log.Fatal(err)
	}
	return result.Content[0].(*mcp.TextContent).Text
}
