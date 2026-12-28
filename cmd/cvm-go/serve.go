package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/gateway"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/transport"
)

const serveUsage = `Usage: cvm-go serve [flags] -- <command> [args...]

Puts a local MCP server on Nostr. It has to speak MCP over stdin and stdout. Each client gets a
process of its own. For example:

  cvm-go serve --name "My server" -- npx -y @modelcontextprotocol/server-everything

The command gets only basic environment variables, such as PATH. Use --env for all others.
`

type serveConfig struct {
	connection
	giftWrap core.GiftWrapMode
	public   bool
	info     core.ServerInfo
	allowed  []nostr.PubKey // empty means everyone
	env      []string       // each as KEY=value
	command  []string
}

func parseServe(args []string) (serveConfig, error) {
	var cfg serveConfig
	var allow []string
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfg.addFlags(flags, defaultRelay)
	flags.Func("gift-wrap-mode", "gift wrap `mode`: optional, ephemeral or persistent (default optional)", func(text string) (err error) {
		cfg.giftWrap, err = core.ParseGiftWrapMode(text)
		return err
	})
	flags.BoolVar(&cfg.public, "public", false, "announce the server on the relays, so that everyone can find it")
	flags.StringVar(&cfg.info.Name, "name", "", "`name` of the server")
	flags.StringVar(&cfg.info.About, "about", "", "`text` that describes the server")
	flags.StringVar(&cfg.info.Website, "website", "", "`url` of the server's website")
	flags.StringVar(&cfg.info.Picture, "picture", "", "`url` of a picture of the server")
	flags.Func("allow", "public `keys` of the clients that may use the server, separated by commas (default everyone)", func(text string) error {
		allow = append(allow, text) // parsed below, because the flag package quotes a wrong value in its error
		return nil
	})
	flags.Func("env", "environment variable for the command, as `KEY=value`; can be repeated", func(text string) error {
		if name, _, ok := strings.Cut(text, "="); !ok || name == "" {
			return errors.New("want KEY=value")
		}
		cfg.env = append(cfg.env, text)
		return nil
	})

	others, command, err := parse(flags, serveUsage, args)
	if err != nil {
		return cfg, err
	}
	if len(others) > 0 || len(command) == 0 {
		return cfg, usageError{errors.New("put the command of the MCP server after --")}
	}
	cfg.command = command
	if allow != nil {
		// An empty list is an error too: it would let everyone in.
		if cfg.allowed, err = parsePubKeys(strings.Join(allow, ",")); err != nil {
			return cfg, usageError{fmt.Errorf("--allow: %w", err)}
		}
	}
	if len(cfg.relays) == 0 {
		cfg.relays = []string{defaultRelay}
	}
	return cfg, nil
}

// serve runs the gateway until ctx ends.
func serve(ctx context.Context, cfg serveConfig, pool relay.Pool, stdout io.Writer) error {
	key, isNew, err := cfg.loadKey(ctx)
	if err != nil {
		return err
	}
	pubKey, err := key.GetPublicKey(ctx)
	if err != nil {
		return fmt.Errorf("getting the public key: %w", err)
	}
	fmt.Fprintln(stdout, "npub:", nip19.EncodeNpub(pubKey))
	fmt.Fprintln(stdout, "hex: ", pubKey.Hex())
	if isNew {
		slog.Warn("this public key is new and changes with every start; set " + keyEnv + " to keep one")
	}
	g := gateway.Gateway{
		Command: cfg.command,
		Env:     cfg.env,
		Server: transport.ServerOptions{
			Signer:     key,
			Pool:       pool,
			Relays:     cfg.relays,
			Info:       cfg.info,
			Encryption: cfg.encryption,
			GiftWrap:   cfg.giftWrap,
			Allowed:    cfg.allowed,
			Announced:  cfg.public,
		},
	}
	return g.Run(ctx)
}
