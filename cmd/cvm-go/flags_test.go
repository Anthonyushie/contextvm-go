package main

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"fiatjaf.com/nostr"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/signer"
)

// checkParse compares what a parse function returned with what a test wants. A wrong command line has
// to be a usageError with wantErr in it.
func checkParse[T any](t *testing.T, got T, err error, want T, wantErr string) {
	t.Helper()
	if wantErr != "" {
		var mistake usageError
		if !errors.As(err, &mistake) || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("got the error %v, want a usageError with %q", err, wantErr)
		}
		return
	}
	if err != nil {
		t.Fatalf("got the error %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestParseServe(t *testing.T) {
	alice, bob := signer.Generate(), signer.Generate()
	pubKeys := []nostr.PubKey{nostr.MustPubKeyFromHex(alice.PubKeyHex), nostr.MustPubKeyFromHex(bob.PubKeyHex)}
	defaults := func(command ...string) serveConfig {
		return serveConfig{connection: connection{relays: []string{defaultRelay}}, command: command}
	}
	tests := []struct {
		name    string
		args    []string
		want    serveConfig
		wantErr string
	}{
		{name: "only a command", args: []string{"--", "server"}, want: defaults("server")},
		{
			name: "every flag",
			args: []string{
				"--relays", "ws://one, wss://two/path,", "--private-key", "secret", "--encryption-mode", "required",
				"--gift-wrap-mode", "persistent", "--public", "--name", "My server", "--about", "Does things",
				"--website", "https://example.com", "--picture", "https://example.com/p.png",
				"--allow", alice.PubKeyHex + "," + bob.Npub, "--env", "A=1", "--env", "B=x=y,z", "--", "server",
			},
			want: serveConfig{
				connection: connection{relays: []string{"ws://one", "wss://two/path"}, key: "secret", encryption: core.EncryptionRequired},
				giftWrap:   core.GiftWrapPersistent,
				public:     true,
				info: core.ServerInfo{
					Name: "My server", About: "Does things", Website: "https://example.com", Picture: "https://example.com/p.png",
				},
				allowed: pubKeys,
				env:     []string{"A=1", "B=x=y,z"},
				command: []string{"server"},
			},
		},
		{
			name: "the command keeps its own flags",
			args: []string{"--", "npx", "-y", "server", "--public", "--", "--relays", "x"},
			want: defaults("npx", "-y", "server", "--public", "--", "--relays", "x"),
		},
		{
			name: "one dash and =",
			args: []string{"-relays=ws://one", "-public=false", "--", "server"},
			want: serveConfig{connection: connection{relays: []string{"ws://one"}}, command: []string{"server"}},
		},
		{
			name: "--allow twice",
			args: []string{"--allow", alice.Npub, "--allow", bob.Npub, "--", "server"},
			want: serveConfig{connection: connection{relays: []string{defaultRelay}}, allowed: pubKeys, command: []string{"server"}},
		},
		{name: "no command", args: []string{"--public"}, wantErr: "after --"},
		{name: "nothing after --", args: []string{"--public", "--"}, wantErr: "after --"},
		{name: "no -- before the command", args: []string{"npx", "server", "--public"}, wantErr: "after --"},
		{name: "no value before --", args: []string{"--name", "--", "server"}, wantErr: "needs an argument"},
		{name: "unknown flag", args: []string{"--nope", "--", "server"}, wantErr: "-nope"},
		{name: "unknown encryption mode", args: []string{"--encryption-mode", "yes", "--", "server"}, wantErr: "unknown encryption mode"},
		{name: "unknown gift wrap mode", args: []string{"--gift-wrap-mode", "yes", "--", "server"}, wantErr: "unknown gift wrap mode"},
		{name: "empty relays", args: []string{"--relays", " ,", "--", "server"}, wantErr: "no relay url"},
		{name: "relay without a scheme", args: []string{"--relays", "relay.example.com", "--", "server"}, wantErr: "not a ws:// or wss:// url"},
		{name: "a flag as the relay", args: []string{"--relays", "--public", "--", "server"}, wantErr: "not a ws:// or wss:// url"},
		{name: "empty allowlist", args: []string{"--allow", "", "--", "server"}, wantErr: "--allow: the list has no public key"},
		{name: "wrong public key", args: []string{"--allow", alice.Npub + ",abc", "--", "server"}, wantErr: "--allow: public key 2 in the list is not a valid npub"},
		{name: "env without a value", args: []string{"--env", "A", "--", "server"}, wantErr: "want KEY=value"},
		{name: "env without a name", args: []string{"--env", "=1", "--", "server"}, wantErr: "want KEY=value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseServe(tt.args)
			checkParse(t, got, err, tt.want, tt.wantErr)
		})
	}
}

// Someone can paste a secret key where a public key belongs. No error may show it.
func TestParseHidesSecrets(t *testing.T) {
	keys := signer.Generate()
	for _, secret := range []string{keys.Nsec, keys.Nsec[:30]} {
		_, err := parseServe([]string{"--allow", secret, "--", "server"})
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Error("--allow accepts a secret key, or its error shows it")
		}
	}
}

func TestParseUse(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    useConfig
		wantErr string
	}{
		{name: "only a server", args: []string{"npub1x"}, want: useConfig{server: "npub1x"}},
		{
			name: "flags after the server",
			args: []string{"npub1x", "--relays", "ws://one", "--stateless", "--private-key", "secret", "--encryption-mode", "disabled"},
			want: useConfig{
				connection: connection{relays: []string{"ws://one"}, key: "secret", encryption: core.EncryptionDisabled},
				server:     "npub1x", stateless: true,
			},
		},
		{name: "flags before the server", args: []string{"--stateless", "npub1x"}, want: useConfig{server: "npub1x", stateless: true}},
		{name: "server after --", args: []string{"--stateless", "--", "npub1x"}, want: useConfig{server: "npub1x", stateless: true}},
		{name: "no server", wantErr: "want one server"},
		{name: "two servers", args: []string{"npub1x", "npub1y"}, wantErr: "want one server"},
		{name: "unknown flag", args: []string{"npub1x", "--public"}, wantErr: "-public"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseUse(tt.args)
			checkParse(t, got, err, tt.want, tt.wantErr)
		})
	}
}

func TestParseCall(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    callConfig
		wantErr string
	}{
		{name: "only a server", args: []string{"npub1x"}, want: callConfig{server: "npub1x"}},
		{name: "only a server and --raw", args: []string{"npub1x", "--raw"}, want: callConfig{server: "npub1x", raw: true}},
		{name: "a tool", args: []string{"npub1x", "echo"}, want: callConfig{server: "npub1x", tool: "echo", arguments: map[string]any{}}},
		{
			name: "flags everywhere",
			args: []string{"--raw", "npub1x", "--relays", "ws://one", "echo", "--stateful", "message=hi", "--private-key", "secret", "n=1"},
			want: callConfig{
				connection: connection{relays: []string{"ws://one"}, key: "secret"},
				server:     "npub1x", tool: "echo", stateful: true, raw: true,
				arguments: map[string]any{"message": "hi", "n": json.RawMessage("1")},
			},
		},
		{
			name: "arguments that look like flags",
			args: []string{"npub1x", "echo", "--stateless", "--", "--raw=1", "a=--raw"},
			want: callConfig{server: "npub1x", tool: "echo", arguments: map[string]any{"--raw": json.RawMessage("1"), "a": "--raw"}},
		},
		{name: "tool: prefix", args: []string{"npub1x", "tool:echo"}, want: callConfig{server: "npub1x", tool: "echo", arguments: map[string]any{}}},
		{name: "no server", args: []string{"--raw"}, wantErr: "want a server"},
		{name: "not key=value", args: []string{"npub1x", "echo", "hi"}, wantErr: `"hi" is not key=value`},
		{name: "both modes", args: []string{"npub1x", "--stateless", "--stateful"}, wantErr: "either --stateless or --stateful"},
		{name: "unknown flag", args: []string{"npub1x", "echo", "--extract", "x"}, wantErr: "-extract"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCall(tt.args)
			checkParse(t, got, err, tt.want, tt.wantErr)
		})
	}
}

func TestParseDiscover(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    discoverConfig
		wantErr string
	}{
		{name: "nothing", want: discoverConfig{relays: []string{defaultRelay}}},
		{name: "every flag", args: []string{"--relays", "ws://one,ws://two", "--raw"}, want: discoverConfig{relays: []string{"ws://one", "ws://two"}, raw: true}},
		{name: "an argument", args: []string{"ws://one"}, wantErr: "only flags"},
		{name: "an argument after --", args: []string{"--", "ws://one"}, wantErr: "only flags"},
		{name: "no value", args: []string{"--relays"}, wantErr: "needs an argument"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseDiscover(tt.args)
			checkParse(t, got, err, tt.want, tt.wantErr)
		})
	}
}

func TestParseArguments(t *testing.T) {
	tests := []struct {
		name    string
		pairs   []string
		want    string // the arguments as JSON
		wantErr string
	}{
		{name: "none", want: `{}`},
		{name: "text", pairs: []string{"a=hello world", "b=⚡"}, want: `{"a":"hello world","b":"⚡"}`},
		{name: "empty text", pairs: []string{"a="}, want: `{"a":""}`},
		{name: "numbers", pairs: []string{"a=5", "b=-1.50", "c=1e3"}, want: `{"a":5,"b":-1.50,"c":1e3}`},
		{name: "long number", pairs: []string{"a=12345678901234567890"}, want: `{"a":12345678901234567890}`},
		{name: "true, false and null", pairs: []string{"a=true", "b=false", "c=null"}, want: `{"a":true,"b":false,"c":null}`},
		{name: "object and list", pairs: []string{`a={"kinds":[1], "limit":10}`, "b=[1,2]"}, want: `{"a":{"kinds":[1],"limit":10},"b":[1,2]}`},
		{name: "quoted text", pairs: []string{`a="5"`}, want: `{"a":"5"}`},
		{name: "almost JSON", pairs: []string{"a={x}", "b=True", "c=007", "d=1.2.3", "e=[1,"}, want: `{"a":"{x}","b":"True","c":"007","d":"1.2.3","e":"[1,"}`},
		{name: "= in the value", pairs: []string{"a=b=c", "b=="}, want: `{"a":"b=c","b":"="}`},
		{name: "the last one wins", pairs: []string{"a=1", "a=2"}, want: `{"a":2}`},
		{name: "no =", pairs: []string{"a=1", "hello"}, wantErr: `"hello" is not key=value`},
		{name: "no key", pairs: []string{"=1"}, wantErr: `"=1" is not key=value`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			arguments, err := parseArguments(tt.pairs)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Errorf("got the error %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("got the error %v", err)
			}
			got, err := json.Marshal(arguments)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			if string(got) != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}

// The flag wins over the environment, and without both there is a new key.
func TestLoadKey(t *testing.T) {
	fromFlag, fromEnv := signer.Generate(), signer.Generate()
	tests := []struct {
		name, flag, env string
		want            string // empty means a new key
	}{
		{name: "flag", flag: fromFlag.Nsec, env: fromEnv.Nsec, want: fromFlag.PubKeyHex},
		{name: "environment", env: fromEnv.SecretHex, want: fromEnv.PubKeyHex},
		{name: "neither"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(keyEnv, tt.env)
			key, isNew, err := connection{key: tt.flag}.loadKey(t.Context())
			if err != nil {
				t.Fatalf("loadKey: %v", err)
			}
			pubKey, err := key.GetPublicKey(t.Context())
			if err != nil {
				t.Fatalf("GetPublicKey: %v", err)
			}
			if isNew != (tt.want == "") {
				t.Errorf("isNew = %v", isNew)
			}
			if tt.want != "" && pubKey.Hex() != tt.want {
				t.Errorf("got the public key %s, want %s", pubKey.Hex(), tt.want)
			}
		})
	}
}
