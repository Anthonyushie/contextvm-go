// Command gateway shows how to use package gateway to put a local stdio MCP
// server on Nostr. Each client gets its own process:
//
//	go run ./examples/gateway -relay ws://localhost:3334 -- go run ./examples/server -stdio
//
// Flags that are not set are read from CVM_RELAY and CVM_SERVER_SK.
// Set CVM_DEBUG=1 to log every raw event sent and received.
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

	"fiatjaf.com/nostr/nip19"

	"github.com/Anthonyushie/contextvm-go/gateway"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

type config struct {
	relay   string
	key     string
	command []string
}

func main() {
	var cfg config
	flag.StringVar(&cfg.relay, "relay", "", "relay `url` (env CVM_RELAY)")
	flag.StringVar(&cfg.key, "key", "", "the server's secret `key`: hex, nsec or bunker url (env CVM_SERVER_SK)")
	flag.Parse()
	cfg.command = flag.Args()
	setFromEnv(&cfg.relay, "CVM_RELAY")
	setFromEnv(&cfg.key, "CVM_SERVER_SK")

	if os.Getenv("CVM_DEBUG") == "1" {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, cfg)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "gateway:", err)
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
	return serve(ctx, cfg, pool, os.Stdout)
}

func serve(ctx context.Context, cfg config, pool relay.Pool, out io.Writer) error {
	if cfg.relay == "" {
		return errors.New("no relay: set -relay or CVM_RELAY")
	}
	if cfg.key == "" {
		return errors.New("no secret key: set CVM_SERVER_SK or -key")
	}
	if len(cfg.command) == 0 {
		return errors.New("no command: put the MCP server command after --")
	}
	key, err := signer.New(ctx, cfg.key, nil)
	if err != nil {
		return err
	}
	pubKey, err := key.GetPublicKey(ctx)
	if err != nil {
		return fmt.Errorf("getting the public key: %w", err)
	}
	fmt.Fprintln(out, "npub:", nip19.EncodeNpub(pubKey))
	fmt.Fprintln(out, "hex: ", pubKey.Hex())

	g := gateway.Gateway{
		Command: cfg.command,
		Server: transport.ServerOptions{
			Signer: key,
			Pool:   pool,
			Relays: []string{cfg.relay},
		},
	}
	return g.Run(ctx)
}
