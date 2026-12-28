package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"slices"
	"sync"
	"time"

	"fiatjaf.com/nostr"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/signer"
)

// Announcer publishes what an MCP server offers, so that clients can find it on
// the relays (CEP-6). Signer, Pool, Relays, and either Server or Upstream are required.
// Do not change the fields after the first call.
type Announcer struct {
	Signer     nostr.Keyer         // the server's key
	Pool       relay.Pool          // connects to the relays
	Relays     []string            // urls of the relays that the server uses
	Server     *mcp.Server         // what to announce
	Info       core.ServerInfo     // describes the server in its announcement
	Encryption core.EncryptionMode // what the server accepts; default core.EncryptionOptional
	GiftWrap   core.GiftWrapMode   // what the server sends; default core.GiftWrapOptional
	ExtraTags  [][]string          // added to every announcement, for example prices (CEP-8)

	// Upstream leads to an MCP server that is not in this program. It is used when Server is nil.
	// Publish calls it once, and closes the connection when it has what it needs. If the transport
	// starts a process, that has to end when ctx ends.
	Upstream func(ctx context.Context) mcp.Transport

	// Bootstrap are more relays that get the announcements, and their deletion. Clients look
	// there for servers whose relays they do not know. It can be empty.
	Bootstrap []string

	mu        sync.Mutex
	published map[int][]string // ids of the events to delete, by kind
	newest    map[int]int64    // time of our newest event, by kind
}

// announcement is an event that we have not signed yet.
type announcement struct {
	kind   int
	result any // the MCP result that becomes the content
	tags   [][]string
}

// Publish announces the server and lists its tools, resources, resource templates
// and prompts, as far as it has them. Each event replaces the one from an earlier
// Publish. When one event fails, Publish still sends the others.
//
// To learn what the server offers, Publish opens an MCP session with it for a moment.
//
// While no relay answers, Publish keeps trying until ctx ends.
func (a *Announcer) Publish(ctx context.Context) error {
	if err := a.check(); err != nil {
		return fmt.Errorf("publishing announcements: %w", err)
	}
	announcements, err := a.describe(ctx)
	errs := []error{err}
	for _, next := range announcements {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if err := a.publish(ctx, next); err != nil {
			errs = append(errs, fmt.Errorf("kind %d: %w", next.kind, err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("publishing announcements: %w", err)
	}
	return nil
}

// Delete asks the relays to delete every event that Publish sent, and tells them the
// reason. It sends one deletion for each kind. Call it after Publish has returned.
//
// Delete waits until every relay has answered or ctx ends, because a program often
// ends right after it. It succeeds if at least one relay accepts each deletion. What
// failed is tried again by the next Delete.
func (a *Announcer) Delete(ctx context.Context, reason string) error {
	if err := a.check(); err != nil {
		return fmt.Errorf("deleting announcements: %w", err)
	}

	// All at the same time, so that a relay that does not answer delays only itself.
	var kinds []int
	results := make(chan error)
	for kind := core.KindServerAnnouncement; kind <= core.KindPromptsList; kind++ {
		kinds = append(kinds, kind)
		go func() { results <- a.deleteKind(ctx, kind, reason) }()
	}
	var errs []error
	for range kinds {
		errs = append(errs, <-results)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("deleting announcements: %w", err)
	}
	return nil
}

func (a *Announcer) check() error {
	switch {
	case a.Signer == nil:
		return errors.New("Signer is missing")
	case a.Pool == nil:
		return errors.New("Pool is missing")
	case len(a.Relays) == 0:
		return errors.New("Relays is empty")
	case a.Server == nil && a.Upstream == nil:
		return errors.New("Server is missing")
	}
	return nil
}

// describe asks the server what it offers. It returns what it could read, even if
// there is an error.
func (a *Announcer) describe(ctx context.Context) ([]announcement, error) {
	var toServer mcp.Transport
	if a.Server != nil {
		clientSide, serverSide := mcp.NewInMemoryTransports()
		serverSession, err := a.Server.Connect(ctx, serverSide, nil)
		if err != nil {
			return nil, fmt.Errorf("connecting to the MCP server: %w", err)
		}
		defer serverSession.Close()
		toServer = clientSide
	} else {
		toServer = a.Upstream(ctx)
	}

	client := mcp.NewClient(
		&mcp.Implementation{Name: "contextvm-go-announcer", Version: "1.0.0"},
		&mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}},
	)
	// Without a version, the client would use one without initialize, which the
	// TypeScript SDK does not know.
	session, err := client.Connect(ctx, toServer, &mcp.ClientSessionOptions{ProtocolVersion: core.StatelessProtocolVersion})
	if err != nil {
		return nil, fmt.Errorf("connecting to the MCP server: %w", err)
	}
	defer session.Close()

	info := session.InitializeResult()
	tags := core.CommonTags(a.Info, a.Encryption, a.GiftWrap)
	announcements := []announcement{{
		kind:   core.KindServerAnnouncement,
		result: info,
		tags:   append(tags, a.ExtraTags...),
	}}

	offers := info.Capabilities
	if offers == nil {
		return announcements, nil
	}
	lists := []struct {
		kind    int
		offered bool
		read    func(context.Context, *mcp.ClientSession) (any, error)
	}{
		{core.KindToolsList, offers.Tools != nil, listTools},
		{core.KindResourcesList, offers.Resources != nil, listResources},
		{core.KindResourceTemplatesList, offers.Resources != nil, listResourceTemplates},
		{core.KindPromptsList, offers.Prompts != nil, listPrompts},
	}
	var errs []error
	for _, list := range lists {
		if !list.offered {
			continue
		}
		result, err := list.read(ctx, session)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		announcements = append(announcements, announcement{kind: list.kind, result: result, tags: a.ExtraTags})
	}
	return announcements, errors.Join(errs...)
}

// The list functions return the server's answer with the items of all its pages.

func listTools(ctx context.Context, session *mcp.ClientSession) (any, error) {
	result, err := session.ListTools(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("listing tools: %w", err)
	}
	if result.Tools, err = collect(session.Tools(ctx, nil)); err != nil {
		return nil, fmt.Errorf("listing tools: %w", err)
	}
	result.NextCursor = ""
	return result, nil
}

func listResources(ctx context.Context, session *mcp.ClientSession) (any, error) {
	result, err := session.ListResources(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("listing resources: %w", err)
	}
	if result.Resources, err = collect(session.Resources(ctx, nil)); err != nil {
		return nil, fmt.Errorf("listing resources: %w", err)
	}
	result.NextCursor = ""
	return result, nil
}

func listResourceTemplates(ctx context.Context, session *mcp.ClientSession) (any, error) {
	result, err := session.ListResourceTemplates(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("listing resource templates: %w", err)
	}
	if result.ResourceTemplates, err = collect(session.ResourceTemplates(ctx, nil)); err != nil {
		return nil, fmt.Errorf("listing resource templates: %w", err)
	}
	result.NextCursor = ""
	return result, nil
}

func listPrompts(ctx context.Context, session *mcp.ClientSession) (any, error) {
	result, err := session.ListPrompts(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("listing prompts: %w", err)
	}
	if result.Prompts, err = collect(session.Prompts(ctx, nil)); err != nil {
		return nil, fmt.Errorf("listing prompts: %w", err)
	}
	result.NextCursor = ""
	return result, nil
}

// collect returns all items. The result is never nil, because nil becomes null in
// JSON and clients expect a list.
func collect[T any](items iter.Seq2[T, error]) ([]T, error) {
	all := []T{}
	for item, err := range items {
		if err != nil {
			return nil, err
		}
		all = append(all, item)
	}
	return all, nil
}

// publish signs next and sends it to the relays.
func (a *Announcer) publish(ctx context.Context, next announcement) error {
	content, err := json.Marshal(next.result)
	if err != nil {
		return fmt.Errorf("encoding the content: %w", err)
	}
	evt, err := signer.Sign(ctx, a.Signer, core.EventTemplate{
		Kind:      next.kind,
		CreatedAt: a.nextTime(next.kind),
		Tags:      next.tags,
		Content:   string(content),
	})
	if err != nil {
		return err
	}
	// Remember it first: even if Publish fails, a relay may have the event.
	a.remember(next.kind, evt.ID.Hex())
	return a.Pool.Publish(ctx, a.targets(), evt)
}

// deleteKind sends one deletion for all our events of kind.
func (a *Announcer) deleteKind(ctx context.Context, kind int, reason string) error {
	ids := a.take(kind)
	if len(ids) == 0 {
		return nil
	}
	var tags [][]string
	for _, id := range ids {
		tags = append(tags, []string{core.TagEvent, id})
	}
	evt, err := signer.Sign(ctx, a.Signer, core.EventTemplate{
		Kind:      core.KindDeletion,
		CreatedAt: time.Now().Unix(),
		Tags:      tags,
		Content:   reason,
	})
	if err == nil {
		err = a.publishToEach(ctx, evt)
	}
	if err != nil {
		a.remember(kind, ids...)
		return fmt.Errorf("kind %d: %w", kind, err)
	}
	return nil
}

// publishToEach is like Pool.Publish, but it does not return before every relay has
// answered or ctx ends.
func (a *Announcer) publishToEach(ctx context.Context, evt nostr.Event) error {
	urls := a.targets()
	results := make(chan error)
	for _, url := range urls {
		go func() { results <- a.Pool.Publish(ctx, []string{url}, evt) }()
	}
	var errs []error
	for range urls {
		if err := <-results; err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) < len(urls) {
		return nil
	}
	return errors.Join(errs...)
}

// targets returns every relay that gets our events.
func (a *Announcer) targets() []string {
	return slices.Concat(a.Relays, a.Bootstrap)
}

// nextTime returns the time for a new event of kind. Relays keep only the newest event,
// and of two events from the same second they may keep the older one. So ours always
// have different times.
func (a *Announcer) nextTime(kind int) int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.newest == nil {
		a.newest = make(map[int]int64)
	}
	a.newest[kind] = max(time.Now().Unix(), a.newest[kind]+1)
	return a.newest[kind]
}

// remember adds ids to the events that Delete has to delete.
func (a *Announcer) remember(kind int, ids ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.published == nil {
		a.published = make(map[int][]string)
	}
	a.published[kind] = append(a.published[kind], ids...)
}

// take returns the events of kind that have to be deleted, and forgets them.
func (a *Announcer) take(kind int) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	ids := a.published[kind]
	delete(a.published, kind)
	return ids
}
