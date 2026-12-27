// Command pubkey prints the public key of a secret key, first as hex and then as
// an npub:
//
//	go run ./internal/cmd/pubkey $CVM_SERVER_SK
//
// In PowerShell, write $env:CVM_SERVER_SK.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"fiatjaf.com/nostr/nip19"

	"github.com/Anthonyushie/contextvm-go/signer"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "pubkey:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) != 1 || args[0] == "" {
		return errors.New("want one argument, a secret key as hex or nsec (is .env loaded?)")
	}
	key, err := signer.New(ctx, args[0], nil)
	if err != nil {
		return err
	}
	pubKey, err := key.GetPublicKey(ctx)
	if err != nil {
		return fmt.Errorf("getting the public key: %w", err)
	}
	fmt.Println(pubKey.Hex())
	fmt.Println(nip19.EncodeNpub(pubKey))
	return nil
}
