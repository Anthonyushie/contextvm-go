package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay/memrelay"
)

// Tests ported from the TypeScript SDK. CONFORMANCE.md lists every case.

const localRelay = "ws://127.0.0.1:8080"

// src/transport/nostr-server/announcement-manager.test.ts: "does not append default bootstrap relays for
// local operational relays", "keeps explicit bootstrap relays even for local operational relays" and
// "skips gracefully when announcement event has no relays configured"
func TestConformanceRelayList_Relays(t *testing.T) {
	tests := []struct {
		name      string
		relays    []string
		bootstrap []string
		wantTags  nostr.Tags
		wantOn    []string // the relays that the list is sent to
		wantErr   string
	}{
		{name: "one relay", relays: []string{relayA}, wantTags: nostr.Tags{{"r", relayA}}, wantOn: []string{relayA}},
		{name: "local relay", relays: []string{localRelay}, wantTags: nostr.Tags{{"r", localRelay}}, wantOn: []string{localRelay}},
		{
			name:   "local relay and a bootstrap relay",
			relays: []string{localRelay}, bootstrap: []string{bootstrapRelay},
			wantTags: nostr.Tags{{"r", localRelay}},
			wantOn:   []string{localRelay, bootstrapRelay},
		},
		{
			name:   "several relays and a bootstrap relay",
			relays: []string{relayB, relayA}, bootstrap: []string{bootstrapRelay},
			wantTags: nostr.Tags{{"r", relayB}, {"r", relayA}},
			wantOn:   []string{relayA, relayB, bootstrapRelay},
		},
		{
			name:   "bootstrap relay that the server uses too",
			relays: []string{relayA}, bootstrap: []string{relayA, bootstrapRelay},
			wantTags: nostr.Tags{{"r", relayA}},
			wantOn:   []string{relayA, bootstrapRelay},
		},
		{
			name:     "different ways to write a url", // the tags have the one that works for every client
			relays:   []string{"ws://A/", relayA, "localhost:3334", "relay.example.com"},
			wantTags: nostr.Tags{{"r", relayA}, {"r", "ws://localhost:3334"}, {"r", "wss://relay.example.com"}},
			wantOn:   []string{relayA, "ws://localhost:3334", "wss://relay.example.com"},
		},
		{name: "no relays", bootstrap: []string{bootstrapRelay}, wantErr: "relays is empty"},
		{name: "invalid url", relays: []string{relayA, "not a url"}, wantErr: `invalid relay url "not a url"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sentTo := make(map[string]bool)
				pool := &testPool{Pool: memrelay.New(), before: func(_ context.Context, urls []string, evt nostr.Event) error {
					for _, url := range urls {
						sentTo[url] = true
					}
					if evt.Kind != 10002 || evt.Content != "" || !reflect.DeepEqual(evt.Tags, tt.wantTags) {
						t.Errorf("published %v, want a kind 10002 event with the tags %v", evt, tt.wantTags)
					}
					return nil
				}}
				err := PublishRelayList(t.Context(), newKey(t), pool, tt.relays, tt.bootstrap)
				if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Fatalf("PublishRelayList returned %v, want %q", err, tt.wantErr)
				}
				on := slices.Sorted(maps.Keys(sentTo))
				if !slices.Equal(on, tt.wantOn) {
					t.Errorf("the list was sent to %v, want %v", on, tt.wantOn)
				}
			})
		})
	}
}

// src/transport/nostr-server/announcement-manager.test.ts: "produces a valid kind:0 event",
// "preserves all optional and custom fields through JSON serialization" and "skips publication when
// profileMetadata is not configured"
func TestConformanceProfile_Content(t *testing.T) {
	tests := []struct {
		name    string
		info    core.ServerInfo
		extra   map[string]any
		want    string // the content
		wantErr string
	}{
		{
			name: "all fields of ServerInfo",
			info: core.ServerInfo{Name: "ContextVM Server", About: `A "public" MCP server`, Website: "https://contextvm.org", Picture: "https://example.com/avatar.png"},
			want: `{"name":"ContextVM Server","about":"A \"public\" MCP server","website":"https://contextvm.org","picture":"https://example.com/avatar.png"}`,
		},
		{name: "only a name", info: core.ServerInfo{Name: "My server"}, want: `{"name":"My server"}`},
		{
			name: "optional and custom fields",
			info: core.ServerInfo{Name: "Profile Name", About: "Profile About", Website: "https://example.com", Picture: "https://example.com/picture.png"},
			extra: map[string]any{
				"banner": "https://example.com/banner.png", "nip05": "server@example.com", "lud16": "tips@getalby.com",
				"custom_flag": true, "changelog_url": "https://example.com/changelog",
			},
			want: `{"name":"Profile Name","about":"Profile About","picture":"https://example.com/picture.png","banner":"https://example.com/banner.png",` +
				`"website":"https://example.com","nip05":"server@example.com","lud16":"tips@getalby.com","custom_flag":true,"changelog_url":"https://example.com/changelog"}`,
		},
		{
			name:  "the same field twice",
			info:  core.ServerInfo{Name: "from info"},
			extra: map[string]any{"name": "from extra", "about": "from extra"},
			want:  `{"name":"from info","about":"from extra"}`,
		},
		{name: "only extra fields", extra: map[string]any{"lud16": "tips@getalby.com"}, want: `{"lud16":"tips@getalby.com"}`},
		{name: "nothing", wantErr: "info and extra are empty"}, // it would clear the profile that the key has
		{name: "not JSON", extra: map[string]any{"field": func() {}}, wantErr: "unsupported type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool := memrelay.New()
				key := newKey(t)
				before := maps.Clone(tt.extra)
				err := PublishProfile(t.Context(), key, pool, []string{relayA, relayB}, []string{bootstrapRelay}, tt.info, tt.extra)
				if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Fatalf("PublishProfile returned %v, want %q", err, tt.wantErr)
				}
				if len(tt.extra) != len(before) {
					t.Errorf("PublishProfile changed extra to %v", tt.extra)
				}
				for _, url := range []string{relayA, relayB, bootstrapRelay} {
					events := stored(t, key, pool, url)
					if tt.wantErr != "" {
						if len(events) != 0 {
							t.Errorf("%s has %v, want nothing", url, events)
						}
						continue
					}
					if len(events) != 1 || events[0].Kind != 0 || len(events[0].Tags) != 0 {
						t.Fatalf("%s has %v, want one kind 0 event without tags", url, events)
					}
					if got, want := parseJSON(t, events[0].Content), parseJSON(t, tt.want); !reflect.DeepEqual(got, want) {
						t.Errorf("%s has the profile %v, want %v", url, got, want)
					}
				}
			})
		})
	}
}

// parseJSON returns content in a form that does not depend on the order of the fields.
func parseJSON(t *testing.T, content string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(content), &value); err != nil {
		t.Fatalf("parsing %s: %v", content, err)
	}
	return value
}

// brokenSigner is a key that cannot sign.
type brokenSigner struct{ nostr.Keyer }

func (brokenSigner) SignEvent(context.Context, *nostr.Event) error { return errors.New("sign failure") }

// src/transport/nostr-server/announcement-manager.test.ts: "logs publication errors and does not throw"
//
// TypeScript logs the error. Ours returns it, so that the program decides.
func TestConformanceProfile_SignFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := memrelay.New()
		key := brokenSigner{newKey(t)}
		err := PublishProfile(t.Context(), key, pool, []string{relayA}, nil, core.ServerInfo{Name: "Failure Case Profile"}, nil)
		if err == nil || !strings.Contains(err.Error(), "sign failure") {
			t.Errorf("PublishProfile returned %v, want the error of the signer", err)
		}
		if events := stored(t, key, pool, relayA); len(events) != 0 {
			t.Errorf("published %v, want nothing", events)
		}
	})
}

// src/transport/nostr-server/announcement-manager.test.ts: "dispatches initialize request and subsequently
// publishes announcement events" and "empty tools list is mapped and published successfully"
func TestConformanceAnnouncement_Content(t *testing.T) {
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

// src/transport/nostr-server/announcement-manager.test.ts: "publishes SERVER_ANNOUNCEMENT_KIND with correct
// tags for initialize result" and "maps ListToolsResultSchema correctly to TOOLS_LIST_KIND"
//
// Every announcement is the answer that the MCP server gave, without a change.
func TestConformanceAnnouncement_ServerAnswers(t *testing.T) {
	kinds := map[string]int{
		"initialize": server, "tools/list": tools, "resources/list": resources,
		"resources/templates/list": templates, "prompts/list": prompts,
	}
	synctest.Test(t, func(t *testing.T) {
		s := newFullServer()
		s.AddTool(&mcp.Tool{
			Name:        "test_tool",
			Description: "A tool",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"count":{"type":"integer","minimum":1}}}`),
		}, nil)
		answers := make(map[int]string)
		s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				result, err := next(ctx, method, req)
				if kind, ok := kinds[method]; ok && err == nil {
					answer, err := json.Marshal(result)
					if err != nil {
						t.Errorf("encoding the answer to %s: %v", method, err)
					}
					answers[kind] = string(answer)
				}
				return result, err
			}
		})
		pool := memrelay.New()
		a := newAnnouncer(t, pool, s)
		a.Encryption = core.EncryptionDisabled
		if err := a.Publish(t.Context()); err != nil {
			t.Fatalf("Publish: %v", err)
		}

		events := announced(t, a, pool, relayA)
		for method, kind := range kinds {
			evt, ok := events[kind]
			if !ok {
				t.Errorf("kind %d is missing", kind)
				continue
			}
			if got, want := parseJSON(t, evt.Content), parseJSON(t, answers[kind]); !reflect.DeepEqual(got, want) {
				t.Errorf("kind %d has the content %v, want the answer to %s: %v", kind, got, method, want)
			}
			if len(evt.Tags) != 0 {
				t.Errorf("kind %d has the tags %v, want none", kind, evt.Tags)
			}
		}
	})
}

// src/transport/nostr-server/announcement-manager.test.ts: "includes support_encryption_ephemeral tag when
// GiftWrapMode is EPHEMERAL", "excludes support_encryption_ephemeral tag when GiftWrapMode is PERSISTENT",
// "custom tags appear in announcement events" and "CEP-8 pricing tag attachment (setPricingTags)"
func TestConformanceAnnouncement_Tags(t *testing.T) {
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
			name:       "ephemeral gift wraps",
			change:     func(a *Announcer) { a.GiftWrap = core.GiftWrapEphemeral },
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

// src/transport/nostr-server-transport.test.ts: "should delete announcements per-kind without cross-kind
// accumulation"
func TestConformanceAnnouncement_Delete(t *testing.T) {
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
