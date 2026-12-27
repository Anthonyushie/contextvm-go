package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
	"github.com/Anthonyushie/contextvm-go/signer"
)

const (
	relayA = "ws://a"
	relayB = "ws://b"

	server    = core.KindServerAnnouncement
	tools     = core.KindToolsList
	resources = core.KindResourcesList
	templates = core.KindResourceTemplatesList
	prompts   = core.KindPromptsList
)

// newMCPServer returns a server called "test-server" without tools, resources and prompts.
func newMCPServer(opts *mcp.ServerOptions) *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "1.0.0"}, opts)
}

func addTools(s *mcp.Server, names ...string) {
	for _, name := range names {
		mcp.AddTool(s, &mcp.Tool{Name: name}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
	}
}

func addResources(s *mcp.Server, names ...string) {
	for _, name := range names {
		s.AddResource(&mcp.Resource{Name: name, URI: "test://" + name}, nil)
	}
}

func addTemplates(s *mcp.Server, names ...string) {
	for _, name := range names {
		s.AddResourceTemplate(&mcp.ResourceTemplate{Name: name, URITemplate: "test://" + name + "/{id}"}, nil)
	}
}

func addPrompts(s *mcp.Server, names ...string) {
	for _, name := range names {
		s.AddPrompt(&mcp.Prompt{Name: name}, nil)
	}
}

// newFullServer returns a server that has one of everything.
func newFullServer() *mcp.Server {
	s := newMCPServer(nil)
	addTools(s, "echo")
	addResources(s, "about")
	addTemplates(s, "file")
	addPrompts(s, "greet")
	return s
}

func newKey(t *testing.T) nostr.Keyer {
	t.Helper()
	key, err := signer.New(t.Context(), signer.Generate().SecretHex, nil)
	if err != nil {
		t.Fatalf("signer.New: %v", err)
	}
	return key
}

func newAnnouncer(t *testing.T, pool relay.Pool, s *mcp.Server) *Announcer {
	t.Helper()
	return &Announcer{Signer: newKey(t), Pool: pool, Relays: []string{relayA}, Server: s}
}

// stored returns the events by key that the relay at url has.
func stored(t *testing.T, key nostr.Keyer, pool relay.Pool, url string, kinds ...nostr.Kind) []nostr.Event {
	t.Helper()
	author, err := key.GetPublicKey(t.Context())
	if err != nil {
		t.Fatalf("GetPublicKey: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events, err := pool.Subscribe(ctx, []string{url}, nostr.Filter{Authors: []nostr.PubKey{author}, Kinds: kinds})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	var found []nostr.Event
	timeout := time.After(time.Millisecond)
	for {
		select {
		case evt := <-events:
			found = append(found, evt)
		case <-timeout:
			return found
		}
	}
}

// announced returns the announcements that the relay at url has, by kind.
func announced(t *testing.T, a *Announcer, pool relay.Pool, url string) map[int]nostr.Event {
	t.Helper()
	byKind := make(map[int]nostr.Event)
	for _, evt := range stored(t, a.Signer, pool, url, server, tools, resources, templates, prompts) {
		if _, twice := byKind[int(evt.Kind)]; twice {
			t.Errorf("the relay has more than one event of kind %d", evt.Kind)
		}
		byKind[int(evt.Kind)] = evt
	}
	return byKind
}

// deletions returns the ids in each deletion on the relay at url, with the announced
// kind that they belong to.
func deletions(t *testing.T, a *Announcer, pool relay.Pool, url, reason string, kindOf map[string]int) map[int][]string {
	t.Helper()
	byKind := make(map[int][]string)
	for _, evt := range stored(t, a.Signer, pool, url, core.KindDeletion) {
		if evt.Content != reason {
			t.Errorf("a deletion has the reason %q, want %q", evt.Content, reason)
		}
		for i, tag := range evt.Tags {
			if len(tag) != 2 || tag[0] != "e" {
				t.Fatalf("a deletion has the tag %q, want an e tag", tag)
			}
			kind := kindOf[tag[1]]
			if kind != kindOf[evt.Tags[0][1]] || (i == 0 && byKind[kind] != nil) {
				t.Errorf("deletion %v: want one deletion for each kind", evt.Tags)
			}
			byKind[kind] = append(byKind[kind], tag[1])
		}
	}
	return byKind
}

// names parses the content as the MCP result that belongs to the kind of evt, and
// returns the names in it.
func names(t *testing.T, evt nostr.Event) []string {
	t.Helper()
	parse := func(result any) {
		if err := json.Unmarshal([]byte(evt.Content), result); err != nil {
			t.Fatalf("kind %d: parsing %s: %v", evt.Kind, evt.Content, err)
		}
	}
	found := []string{}
	switch evt.Kind {
	case server:
		var result mcp.InitializeResult
		parse(&result)
		if result.ProtocolVersion != "2025-11-25" || result.Capabilities == nil || result.ServerInfo == nil {
			t.Fatalf("incomplete initialize result: %s", evt.Content)
		}
		found = append(found, result.ServerInfo.Name)
	case tools:
		var result mcp.ListToolsResult
		parse(&result)
		for _, tool := range result.Tools {
			if tool.InputSchema == nil {
				t.Errorf("tool %s has no input schema", tool.Name)
			}
			found = append(found, tool.Name)
		}
	case resources:
		var result mcp.ListResourcesResult
		parse(&result)
		for _, resource := range result.Resources {
			found = append(found, resource.Name)
		}
	case templates:
		var result mcp.ListResourceTemplatesResult
		parse(&result)
		for _, template := range result.ResourceTemplates {
			found = append(found, template.Name)
		}
	case prompts:
		var result mcp.ListPromptsResult
		parse(&result)
		for _, prompt := range result.Prompts {
			found = append(found, prompt.Name)
		}
	default:
		t.Fatalf("unexpected kind %d", evt.Kind)
	}
	for _, unwanted := range []string{"null", "nextCursor"} {
		if strings.Contains(evt.Content, unwanted) {
			t.Errorf("kind %d contains %s: %s", evt.Kind, unwanted, evt.Content)
		}
	}
	return found
}

func TestPublishContent(t *testing.T) {
	tests := []struct {
		name string
		opts *mcp.ServerOptions
		add  func(*mcp.Server)
		want map[int][]string // the names in each event
	}{
		{name: "nothing", want: map[int][]string{server: {"test-server"}}},
		{
			name: "one of everything",
			add: func(s *mcp.Server) {
				addTools(s, "echo")
				addResources(s, "about")
				addTemplates(s, "file")
				addPrompts(s, "greet")
			},
			want: map[int][]string{server: {"test-server"}, tools: {"echo"}, resources: {"about"}, templates: {"file"}, prompts: {"greet"}},
		},
		{
			name: "only tools",
			add:  func(s *mcp.Server) { addTools(s, "add", "echo") },
			want: map[int][]string{server: {"test-server"}, tools: {"add", "echo"}},
		},
		{
			name: "only resource templates", // MCP has one capability for resources and templates
			add:  func(s *mcp.Server) { addTemplates(s, "file") },
			want: map[int][]string{server: {"test-server"}, resources: {}, templates: {"file"}},
		},
		{
			name: "can have tools and prompts, but has none",
			opts: &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}, Prompts: &mcp.PromptCapabilities{}}},
			want: map[int][]string{server: {"test-server"}, tools: {}, prompts: {}},
		},
		{
			name: "several pages",
			opts: &mcp.ServerOptions{PageSize: 2},
			add: func(s *mcp.Server) {
				addTools(s, "a", "b", "c", "d", "e")
				addResources(s, "a", "b", "c")
				addTemplates(s, "a", "b", "c", "d")
				addPrompts(s, "a", "b", "c")
			},
			want: map[int][]string{
				server: {"test-server"}, tools: {"a", "b", "c", "d", "e"},
				resources: {"a", "b", "c"}, templates: {"a", "b", "c", "d"}, prompts: {"a", "b", "c"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newMCPServer(tt.opts)
				if tt.add != nil {
					tt.add(s)
				}
				pool := memrelay.New()
				a := newAnnouncer(t, pool, s)
				if err := a.Publish(t.Context()); err != nil {
					t.Fatalf("Publish: %v", err)
				}
				got := make(map[int][]string)
				for kind, evt := range announced(t, a, pool, relayA) {
					got[kind] = names(t, evt)
				}
				if !reflect.DeepEqual(got, tt.want) {
					t.Errorf("announced %v, want %v", got, tt.want)
				}
				synctest.Wait()
				for range s.Sessions() {
					t.Error("the MCP session is still open")
				}
			})
		})
	}
}

func TestPublishTags(t *testing.T) {
	price := []string{"cap", "tool:echo", "10", "sats"}
	tests := []struct {
		name       string
		change     func(*Announcer)
		wantServer nostr.Tags
		wantLists  nostr.Tags
	}{
		{
			name:       "defaults",
			change:     func(*Announcer) {},
			wantServer: nostr.Tags{{"support_encryption"}, {"support_encryption_ephemeral"}},
		},
		{
			name: "everything",
			change: func(a *Announcer) {
				a.Info = core.ServerInfo{Name: "My server", About: "It echoes", Website: "https://example.com", Picture: "https://example.com/p.png"}
				a.Encryption, a.GiftWrap = core.EncryptionRequired, core.GiftWrapPersistent
				a.ExtraTags = [][]string{price, {"pmi", "bitcoin-lightning-bolt11"}}
			},
			wantServer: nostr.Tags{
				{"name", "My server"}, {"about", "It echoes"}, {"website", "https://example.com"}, {"picture", "https://example.com/p.png"},
				{"support_encryption"}, price, {"pmi", "bitcoin-lightning-bolt11"},
			},
			wantLists: nostr.Tags{price, {"pmi", "bitcoin-lightning-bolt11"}},
		},
		{
			name:   "no tags at all",
			change: func(a *Announcer) { a.Encryption = core.EncryptionDisabled },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				a := newAnnouncer(t, pool, newFullServer())
				tt.change(a)
				if err := a.Publish(t.Context()); err != nil {
					t.Fatalf("Publish: %v", err)
				}
				events := announced(t, a, pool, relayA)
				if len(events) != 5 {
					t.Errorf("announced %d events, want 5", len(events))
				}
				for kind, evt := range events {
					want := tt.wantLists
					if kind == server {
						want = tt.wantServer
					}
					if len(evt.Tags)+len(want) > 0 && !reflect.DeepEqual(evt.Tags, want) {
						t.Errorf("kind %d has the tags %v, want %v", kind, evt.Tags, want)
					}
				}
			})
		})
	}
}

// Every Publish replaces the events of the one before, even within the same second.
func TestPublishAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		s := newFullServer()
		a := newAnnouncer(t, pool, s)
		live, err := pool.Subscribe(t.Context(), a.Relays, nostr.Filter{})
		if err != nil {
			t.Fatalf("Subscribe: %v", err)
		}
		want := []string{"echo"}
		last := make(map[nostr.Kind]nostr.Event)
		for _, wait := range []time.Duration{0, 0, 0, 0, time.Hour, 0} {
			time.Sleep(wait)
			name := "tool-" + string(rune('a'+len(want)))
			addTools(s, name)
			want = append(want, name)
			if err := a.Publish(t.Context()); err != nil {
				t.Fatalf("Publish: %v", err)
			}
			for range 5 {
				evt := <-live
				if before, ok := last[evt.Kind]; ok && evt.CreatedAt <= before.CreatedAt {
					t.Errorf("kind %d: created at %d, not after the last one at %d", evt.Kind, evt.CreatedAt, before.CreatedAt)
				}
				if ahead := evt.CreatedAt - nostr.Now(); ahead < 0 || ahead > 5 {
					t.Errorf("kind %d: created %d seconds from now", evt.Kind, ahead)
				}
				last[evt.Kind] = evt
			}
		}
		events := announced(t, a, pool, relayA)
		for kind, evt := range events {
			if evt.ID != last[evt.Kind].ID {
				t.Errorf("kind %d: the relay does not have the last event", kind)
			}
		}
		if got := names(t, events[tools]); len(events) != 5 || !slices.Equal(got, want) {
			t.Errorf("the relay has %d events with the tools %v, want 5 with %v", len(events), got, want)
		}
	})
}

func TestDelete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		a := newAnnouncer(t, pool, newFullServer())
		if err := a.Delete(t.Context(), "nothing yet"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if got := stored(t, a.Signer, pool, relayA); len(got) != 0 {
			t.Errorf("without announcements, Delete sent %v", got)
		}

		kindOf := make(map[string]int)
		publish := func(want map[int][]string) {
			if err := a.Publish(t.Context()); err != nil {
				t.Fatalf("Publish: %v", err)
			}
			for kind, evt := range announced(t, a, pool, relayA) {
				kindOf[evt.ID.Hex()] = kind
				want[kind] = append(want[kind], evt.ID.Hex())
			}
		}
		check := func(reason string, want map[int][]string) {
			t.Helper()
			if err := a.Delete(t.Context(), reason); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			// A second Delete has nothing to do.
			if err := a.Delete(t.Context(), "again"); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			if got := deletions(t, a, pool, relayA, reason, kindOf); len(want) != 5 || !reflect.DeepEqual(got, want) {
				t.Errorf("deleted %v, want %v", got, want)
			}
		}

		want := make(map[int][]string)
		publish(want)
		publish(want)
		check("Service offline", want)

		// The server comes back. The memory relay keeps the old deletions, so use another one.
		pool = memrelay.New()
		a.Pool = pool
		want = make(map[int][]string)
		publish(want)
		check("", want)
	})
}

// testPool is a memory relay whose Publish first calls before. An error from that is
// the answer to the event.
type testPool struct {
	*memrelay.Pool
	before func(ctx context.Context, urls []string, evt nostr.Event) error
}

func (p *testPool) Publish(ctx context.Context, urls []string, evt nostr.Event) error {
	if err := p.before(ctx, urls, evt); err != nil {
		return err
	}
	return p.Pool.Publish(ctx, urls, evt)
}

var errRefused = errors.New("refused")

func TestPublishFails(t *testing.T) {
	all := []int{server, tools, resources, templates, prompts}
	tests := []struct {
		name    string
		refuse  int    // the relay refuses this kind
		broken  string // the MCP server cannot answer this method
		want    []int  // the kinds that the relay has
		wantErr string
	}{
		{name: "nothing", want: all},
		{name: "relay refuses the server", refuse: server, want: []int{tools, resources, templates, prompts}, wantErr: "kind 11316: refused"},
		{name: "relay refuses a list", refuse: resources, want: []int{server, tools, templates, prompts}, wantErr: "kind 11318: refused"},
		{name: "initialize", broken: "initialize", wantErr: "connecting to the MCP server"},
		{name: "tools", broken: "tools/list", want: []int{server, resources, templates, prompts}, wantErr: "listing tools"},
		{name: "resources", broken: "resources/list", want: []int{server, tools, templates, prompts}, wantErr: "listing resources"},
		{name: "templates", broken: "resources/templates/list", want: []int{server, tools, resources, prompts}, wantErr: "listing resource templates"},
		{name: "prompts", broken: "prompts/list", want: []int{server, tools, resources, templates}, wantErr: "listing prompts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := &testPool{Pool: memrelay.New(), before: func(_ context.Context, _ []string, evt nostr.Event) error {
					if int(evt.Kind) == tt.refuse {
						return errRefused
					}
					return nil
				}}
				s := newFullServer()
				s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
					return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
						if method == tt.broken {
							return nil, errors.New("broken")
						}
						return next(ctx, method, req)
					}
				})
				a := newAnnouncer(t, pool, s)
				err := a.Publish(t.Context())
				if tt.wantErr == "" && err != nil {
					t.Errorf("Publish: %v", err)
				}
				if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Errorf("Publish returned %v, want %q", err, tt.wantErr)
				}
				got := slices.Sorted(maps.Keys(announced(t, a, pool, relayA)))
				if !slices.Equal(got, tt.want) {
					t.Errorf("announced the kinds %v, want %v", got, tt.want)
				}
			})
		})
	}
}

// When ctx ends while Publish waits for a relay, that relay may already have the event,
// so Delete has to delete it.
func TestPublishStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sent []string
		pool := &testPool{Pool: memrelay.New(), before: func(ctx context.Context, _ []string, evt nostr.Event) error {
			if evt.Kind == core.KindDeletion {
				return nil
			}
			sent = append(sent, evt.ID.Hex())
			if evt.Kind == tools {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}}
		a := newAnnouncer(t, pool, newFullServer())
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if err := a.Publish(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Publish returned %v, want %v", err, context.DeadlineExceeded)
		}
		if len(sent) != 2 {
			t.Fatalf("sent %d events, want the first two", len(sent))
		}

		if err := a.Delete(t.Context(), "stopped"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		want := map[int][]string{server: {sent[0]}, tools: {sent[1]}}
		if got := deletions(t, a, pool, relayA, "stopped", map[string]int{sent[0]: server, sent[1]: tools}); !reflect.DeepEqual(got, want) {
			t.Errorf("deleted %v, want %v", got, want)
		}

		// ctx has ended, so this sends nothing.
		if err := a.Publish(ctx); !errors.Is(err, context.DeadlineExceeded) || len(sent) != 2 {
			t.Errorf("Publish returned %v and sent %d events, want %v and none", err, len(sent)-2, context.DeadlineExceeded)
		}
	})
}

// Delete with two relays that treat deletions differently.
func TestDeleteWithTwoRelays(t *testing.T) {
	refuse := func(context.Context) error { return errRefused }
	accept := func(context.Context) error { return nil }
	slow := func(context.Context) error { time.Sleep(3 * time.Second); return nil }
	silent := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	const limit = 10 * time.Second
	tests := []struct {
		name         string
		a, b         func(context.Context) error
		wantA, wantB int // how many deletions each relay has
		wantTime     time.Duration
		wantErr      error
	}{
		{name: "both accept", a: accept, b: accept, wantA: 5, wantB: 5},
		{name: "one refuses", a: accept, b: refuse, wantA: 5},
		{name: "both refuse", a: refuse, b: refuse, wantErr: errRefused},
		{name: "one is slow", a: accept, b: slow, wantA: 5, wantB: 5, wantTime: 3 * time.Second},
		{name: "one does not answer", a: silent, b: accept, wantB: 5, wantTime: limit},
		{name: "none answers", a: silent, b: silent, wantTime: limit, wantErr: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				answers := map[string]func(context.Context) error{relayA: tt.a, relayB: tt.b}
				pool := &testPool{Pool: memrelay.New(), before: func(ctx context.Context, urls []string, evt nostr.Event) error {
					if evt.Kind != core.KindDeletion {
						return nil
					}
					mu.Lock()
					answer := answers[urls[0]]
					mu.Unlock()
					return answer(ctx)
				}}
				a := newAnnouncer(t, pool, newFullServer())
				a.Relays = []string{relayA, relayB}
				if err := a.Publish(t.Context()); err != nil {
					t.Fatalf("Publish: %v", err)
				}

				ctx, cancel := context.WithTimeout(t.Context(), limit)
				defer cancel()
				start := time.Now()
				err := a.Delete(ctx, "bye")
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("Delete returned %v, want %v", err, tt.wantErr)
				}
				if took := time.Since(start); took != tt.wantTime {
					t.Errorf("Delete took %v, want %v", took, tt.wantTime)
				}
				gotA := len(stored(t, a.Signer, pool, relayA, core.KindDeletion))
				gotB := len(stored(t, a.Signer, pool, relayB, core.KindDeletion))
				if gotA != tt.wantA || gotB != tt.wantB {
					t.Errorf("the relays have %d and %d deletions, want %d and %d", gotA, gotB, tt.wantA, tt.wantB)
				}

				// The next Delete sends only what failed.
				mu.Lock()
				answers[relayA], answers[relayB] = accept, accept
				mu.Unlock()
				if err := a.Delete(t.Context(), "bye"); err != nil {
					t.Fatalf("second Delete: %v", err)
				}
				again := len(stored(t, a.Signer, pool, relayA, core.KindDeletion)) - gotA
				if want := map[bool]int{true: 5, false: 0}[tt.wantErr != nil]; again != want {
					t.Errorf("the second Delete sent %d deletions, want %d", again, want)
				}
			})
		})
	}
}

func TestAnnouncerChecksFields(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Announcer)
		want   string
	}{
		{name: "signer", change: func(a *Announcer) { a.Signer = nil }, want: "Signer is missing"},
		{name: "pool", change: func(a *Announcer) { a.Pool = nil }, want: "Pool is missing"},
		{name: "relays", change: func(a *Announcer) { a.Relays = nil }, want: "Relays is empty"},
		{name: "server", change: func(a *Announcer) { a.Server = nil }, want: "Server is missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newAnnouncer(t, memrelay.New(), newFullServer())
			tt.change(a)
			if err := a.Publish(t.Context()); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Publish returned %v, want %q", err, tt.want)
			}
			if err := a.Delete(t.Context(), "bye"); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Delete returned %v, want %q", err, tt.want)
			}
		})
	}
}
