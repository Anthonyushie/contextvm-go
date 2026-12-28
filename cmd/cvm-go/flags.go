package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
	"github.com/Anthonyushie/contextvm-go/transport"
)

const (
	defaultRelay = "wss://relay.contextvm.org" // the same as in cvmi
	keyEnv       = "CVM_PRIVATE_KEY"
)

// helpRequest is what the parse functions return for -h.
type helpRequest struct{ text string }

func (h helpRequest) Error() string { return h.text }

// usageError is a mistake in the command line.
type usageError struct{ error }

// parse reads the flags in args, which can also stand between and after the other arguments. It
// returns those, and what comes after "--", where nothing is a flag.
func parse(flags *flag.FlagSet, usage string, args []string) (others, after []string, err error) {
	flags.SetOutput(io.Discard) // run prints the errors and the help
	if i := slices.Index(args, "--"); i >= 0 {
		args, after = args[:i], args[i+1:]
	}
	for {
		// The flag package stops at the first argument that is not a flag.
		err := flags.Parse(args)
		if errors.Is(err, flag.ErrHelp) {
			return nil, nil, helpRequest{usage + describe(flags)}
		}
		if err != nil {
			return nil, nil, usageError{err}
		}
		if flags.NArg() == 0 {
			return others, after, nil
		}
		others = append(others, flags.Arg(0))
		args = flags.Args()[1:]
	}
}

// describe lists the flags with two dashes, like cvmi. PrintDefaults of the flag package shows one.
func describe(flags *flag.FlagSet) string {
	var text strings.Builder
	flags.VisitAll(func(f *flag.Flag) {
		if text.Len() == 0 {
			text.WriteString("\nFlags:\n")
		}
		value, usage := flag.UnquoteUsage(f)
		fmt.Fprintf(&text, "  %s\n        %s\n", strings.TrimSpace("--"+f.Name+" "+value), usage)
	})
	return text.String()
}

// connection holds the flags that serve, use and call have in common.
type connection struct {
	relays     []string            // from --relays, else empty
	key        string              // from --private-key, else empty
	encryption core.EncryptionMode // default core.EncryptionOptional
}

func (c *connection) addFlags(flags *flag.FlagSet, defaultRelays string) {
	addRelays(flags, &c.relays, defaultRelays)
	flags.StringVar(&c.key, "private-key", "", "your secret `key`: hex, nsec or bunker url (default "+keyEnv+", else a new key).\n"+
		"        Other programs on this computer can see a flag, so "+keyEnv+" is safer")
	flags.Func("encryption-mode", "encryption `mode`: optional, required or disabled (default optional)", func(text string) (err error) {
		c.encryption, err = core.ParseEncryptionMode(text)
		return err
	})
}

func addRelays(flags *flag.FlagSet, relays *[]string, defaultRelays string) {
	flags.Func("relays", "relay `urls`, separated by commas (default "+defaultRelays+")", func(text string) (err error) {
		*relays, err = parseRelays(text)
		return err
	})
}

// loadKey returns the key from the flag or the environment. Without one, it makes a new key.
func (c connection) loadKey(ctx context.Context) (key nostr.Keyer, isNew bool, err error) {
	input := c.key
	if input == "" {
		input = os.Getenv(keyEnv)
	}
	if input == "" {
		isNew = true
		input = signer.Generate().SecretHex
	}
	key, err = signer.New(ctx, input, nil)
	return key, isNew, err
}

// clientOptions finds out how to reach server, an npub, nprofile or hex public key.
func (c connection) clientOptions(ctx context.Context, pool relay.Pool, server string) (transport.ClientOptions, error) {
	key, _, err := c.loadKey(ctx)
	if err != nil {
		return transport.ClientOptions{}, err
	}
	relays, pubKey, err := transport.ResolveRelays(ctx, pool, server, c.relays, []string{defaultRelay}, nil)
	if err != nil {
		return transport.ClientOptions{}, err
	}
	return transport.ClientOptions{
		Signer: key, Pool: pool, Relays: relays, ServerPubKey: pubKey, Encryption: c.encryption,
	}, nil
}

// splitList splits text at its commas, and drops spaces and empty parts.
func splitList(text string) []string {
	var parts []string
	for part := range strings.SplitSeq(text, ",") {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}

func parseRelays(text string) ([]string, error) {
	relays := splitList(text)
	if len(relays) == 0 {
		return nil, errors.New("no relay url")
	}
	for _, relay := range relays {
		parsed, err := url.Parse(relay)
		if err != nil || (parsed.Scheme != "ws" && parsed.Scheme != "wss") || parsed.Hostname() == "" {
			return nil, fmt.Errorf("%q is not a ws:// or wss:// url", relay)
		}
	}
	return relays, nil
}

// parsePubKeys reads npubs and hex public keys. Its errors do not quote them, because someone can
// paste a secret key by mistake.
func parsePubKeys(text string) ([]nostr.PubKey, error) {
	var keys []nostr.PubKey
	for i, part := range splitList(text) {
		key, err := parsePubKey(part)
		if err != nil {
			return nil, fmt.Errorf("public key %d in the list is %w", i+1, err)
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil, errors.New("the list has no public key")
	}
	return keys, nil
}

func parsePubKey(text string) (nostr.PubKey, error) {
	errInvalid := errors.New("not a valid npub or hex public key")
	if _, value, err := nip19.Decode(text); err == nil {
		if key, ok := value.(nostr.PubKey); ok {
			return key, nil
		}
		return nostr.ZeroPK, errInvalid
	}
	// PubKeyFromHex accepts some text that is not hex, so check that first.
	if _, err := hex.DecodeString(text); err != nil {
		return nostr.ZeroPK, errInvalid
	}
	key, err := nostr.PubKeyFromHex(text)
	if err != nil {
		return nostr.ZeroPK, errInvalid
	}
	return key, nil
}

// parseArguments reads the arguments of a tool, each one as key=value. A value that is JSON is sent
// as it is, and any other value as a string.
func parseArguments(pairs []string) (map[string]any, error) {
	arguments := make(map[string]any, len(pairs))
	for _, pair := range pairs {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("%q is not key=value", pair)
		}
		if json.Valid([]byte(value)) {
			arguments[key] = json.RawMessage(value) // keeps every digit of a long number
		} else {
			arguments[key] = value
		}
	}
	return arguments, nil
}
