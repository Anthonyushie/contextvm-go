// Command proxy shows how to use package proxy to bridge a remote ContextVM
// server to local stdin and stdout, so any MCP client can use it:
//
//	go run ./examples/proxy -server npub1... -relay ws://localhost:3334
//
// Stdout belongs to MCP messages, so logs go to stderr.
// Flags that are not set are read from CVM_SERVER, CVM_RELAY and CVM_CLIENT_SK.
// Set CVM_DEBUG=1 to log every raw event sent and received.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/proxy"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

const defaultRelay = "wss://relay.contextvm.org"

type config struct {
	relay  string
	key    string
	server string
}

func main() {
	var cfg config
	flag.StringVar(&cfg.server, "server", "", "the server's public `key`: npub, nprofile or hex (env CVM_SERVER)")
	flag.StringVar(&cfg.relay, "relay", "", "relay `url` (env CVM_RELAY, then nprofile hints or CEP-17 relay list)")
	flag.StringVar(&cfg.key, "key", "", "your secret `key`: hex, nsec or bunker url (env CVM_CLIENT_SK)")
	flag.Parse()
	setFromEnv(&cfg.server, "CVM_SERVER")
	setFromEnv(&cfg.relay, "CVM_RELAY")
	setFromEnv(&cfg.key, "CVM_CLIENT_SK")

	if os.Getenv("CVM_DEBUG") == "1" {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, cfg)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "proxy:", err)
		os.Exit(1)
	}
}

func setFromEnv(value *string, name string) {
	if *value == "" {
		*value = os.Getenv(name)
	}
}

func run(ctx context.Context, cfg config) error {
	pool := relay.NewNostrPool()
	defer pool.Close()
	return runProxy(ctx, cfg, pool, &mcp.StdioTransport{})
}

func runProxy(ctx context.Context, cfg config, pool relay.Pool, local mcp.Transport) error {
	if cfg.server == "" {
		return errors.New("no server: set -server or CVM_SERVER")
	}
	if cfg.key == "" {
		return errors.New("no secret key: set CVM_CLIENT_SK or -key")
	}
	var configured []string
	if cfg.relay != "" {
		configured = []string{cfg.relay}
	}
	relays, serverPK, err := transport.ResolveRelays(ctx, pool, cfg.server, configured, []string{defaultRelay}, nil)
	if err != nil {
		return err
	}
	key, err := signer.New(ctx, cfg.key, nil)
	if err != nil {
		return err
	}
	return proxy.Run(ctx, local, transport.ClientOptions{
		Signer:       key,
		Pool:         pool,
		Relays:       relays,
		ServerPubKey: serverPK,
	})
}
