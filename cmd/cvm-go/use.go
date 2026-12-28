package main

import (
	"context"
	"errors"
	"flag"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/proxy"
	"github.com/Anthonyushie/contextvm-go/relay"
)

const useUsage = `Usage: cvm-go use <server> [flags]

Connects to a remote server, an npub, nprofile or hex public key, and speaks MCP over stdin and stdout.
MCP clients can start it like any local server, for example with this configuration:

  {"command": "cvm-go", "args": ["use", "npub1..."]}
`

// serverRelays says which relays use and call work with when --relays is not set.
const serverRelays = "the server's own, else " + defaultRelay

type useConfig struct {
	connection
	server    string
	stateless bool
}

func parseUse(args []string) (useConfig, error) {
	var cfg useConfig
	flags := flag.NewFlagSet("use", flag.ContinueOnError)
	cfg.addFlags(flags, serverRelays)
	flags.BoolVar(&cfg.stateless, "stateless", false, "skip the MCP handshake with the server")
	others, after, err := parse(flags, useUsage, args)
	if err != nil {
		return cfg, err
	}
	others = append(others, after...)
	if len(others) != 1 {
		return cfg, usageError{errors.New("want one server: an npub, nprofile or hex public key")}
	}
	cfg.server = others[0]
	return cfg, nil
}

// use runs the proxy until stdin closes or ctx ends. Stdout belongs to the MCP messages, so nothing
// else may be printed there.
func use(ctx context.Context, cfg useConfig, pool relay.Pool) error {
	options, err := cfg.clientOptions(ctx, pool, cfg.server)
	if err != nil {
		return err
	}
	options.Stateless = cfg.stateless
	return proxy.Run(ctx, &mcp.StdioTransport{}, options)
}
