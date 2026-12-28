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
	"syscall"

	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
)

const usage = `cvm-go connects MCP servers and clients over Nostr (ContextVM).

Usage: cvm-go <command> [flags]

Commands:
  keygen    Create a new key pair
  serve     Put a local MCP server on Nostr
  use       Use a remote server as if it were a local stdio server
  call      List what a server offers, or call one of its tools
  discover  List the public servers on a relay

"cvm-go <command> -h" shows the flags of a command.
Set CVM_DEBUG=1 to log every raw event sent and received.
`

func main() {
	if os.Getenv("CVM_DEBUG") == "1" {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run executes one command and returns the exit code: 0 for success, 1 for a failure and 2 for a
// mistake in the command line.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	name, args := args[0], args[1:]
	pool := relay.NewNostrPool() // connects only when a command uses it
	defer pool.Close()

	var err error
	switch name {
	case "keygen":
		err = keygen(args, stdout)
	case "serve":
		var cfg serveConfig
		if cfg, err = parseServe(args); err == nil {
			err = serve(ctx, cfg, pool, stdout)
		}
	case "use":
		var cfg useConfig
		if cfg, err = parseUse(args); err == nil {
			err = use(ctx, cfg, pool)
		}
	case "call":
		var cfg callConfig
		if cfg, err = parseCall(args); err == nil {
			err = call(ctx, cfg, pool, stdout)
		}
	case "discover":
		var cfg discoverConfig
		if cfg, err = parseDiscover(args); err == nil {
			err = discover(ctx, cfg, pool, stdout)
		}
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "cvm-go: there is no command %q\n\n%s", name, usage)
		return 2
	}

	var help helpRequest
	var mistake usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &help):
		fmt.Fprint(stdout, help.text)
		return 0
	case errors.As(err, &mistake):
		fmt.Fprintf(stderr, "cvm-go %s: %v\nRun \"cvm-go %s -h\" for help.\n", name, err, name)
		return 2
	default:
		fmt.Fprintf(stderr, "cvm-go %s: %v\n", name, err)
		return 1
	}
}

const keygenUsage = `Usage: cvm-go keygen

Prints a new key pair. Keep the first two lines secret: they are the same key in two forms.
`

func keygen(args []string, stdout io.Writer) error {
	others, after, err := parse(flag.NewFlagSet("keygen", flag.ContinueOnError), keygenUsage, args)
	if err != nil {
		return err
	}
	if len(others)+len(after) > 0 {
		return usageError{errors.New("keygen takes no arguments")}
	}
	keys := signer.Generate()
	fmt.Fprintln(stdout, "secret hex:", keys.SecretHex)
	fmt.Fprintln(stdout, "nsec:      ", keys.Nsec)
	fmt.Fprintln(stdout, "pubkey hex:", keys.PubKeyHex)
	fmt.Fprintln(stdout, "npub:      ", keys.Npub)
	return nil
}
