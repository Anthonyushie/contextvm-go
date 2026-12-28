package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"text/tabwriter"
	"time"

	"fiatjaf.com/nostr"
	"fiatjaf.com/nostr/nip19"

	"github.com/Anthonyushie/contextvm-go/core"
	"github.com/Anthonyushie/contextvm-go/relay"
)

const discoverUsage = `Usage: cvm-go discover [flags]

Lists the public servers that are announced on the relays, the newest first.
`

// readTime is how long we read the events that the relays sent. They have all arrived by then, so this
// is only the time to pick them up.
const readTime = 200 * time.Millisecond

type discoverConfig struct {
	relays []string
	raw    bool
}

func parseDiscover(args []string) (discoverConfig, error) {
	var cfg discoverConfig
	flags := flag.NewFlagSet("discover", flag.ContinueOnError)
	addRelays(flags, &cfg.relays, defaultRelay)
	flags.BoolVar(&cfg.raw, "raw", false, "print the servers as compact JSON")
	others, after, err := parse(flags, discoverUsage, args)
	if err != nil {
		return cfg, err
	}
	if len(others)+len(after) > 0 {
		return cfg, usageError{errors.New("discover takes only flags")}
	}
	if len(cfg.relays) == 0 {
		cfg.relays = []string{defaultRelay}
	}
	return cfg, nil
}

// announcedServer is one server in the output. The JSON names are the same as in cvmi, which has no
// npub and no toolCount.
type announcedServer struct {
	PubKey             string `json:"pubkey"`
	Npub               string `json:"npub"`
	Name               string `json:"name,omitempty"`
	About              string `json:"about,omitempty"`
	Website            string `json:"website,omitempty"`
	SupportsEncryption bool   `json:"supportsEncryption"`
	ToolCount          *int   `json:"toolCount,omitempty"` // nil when the server did not announce its tools
	EventID            string `json:"eventId"`
	CreatedAt          int64  `json:"createdAt"`
}

// discover prints the servers that are announced on the relays.
func discover(ctx context.Context, cfg discoverConfig, pool relay.Pool, stdout io.Writer) error {
	announcements, err := newest(ctx, pool, cfg.relays, nostr.Filter{Kinds: []nostr.Kind{core.KindServerAnnouncement}})
	if err != nil {
		return fmt.Errorf("looking for servers: %w", err)
	}
	servers := []announcedServer{} // not nil, so that it is [] in JSON
	if len(announcements) > 0 {
		filter := nostr.Filter{Kinds: []nostr.Kind{core.KindToolsList}}
		for pubKey := range announcements {
			filter.Authors = append(filter.Authors, pubKey)
		}
		toolLists, err := newest(ctx, pool, cfg.relays, filter)
		if err != nil {
			return fmt.Errorf("looking for the tools of the servers: %w", err)
		}
		for pubKey, evt := range announcements {
			servers = append(servers, describeServer(evt, toolLists[pubKey]))
		}
	}
	slices.SortFunc(servers, func(a, b announcedServer) int {
		return cmp.Or(cmp.Compare(b.CreatedAt, a.CreatedAt), cmp.Compare(a.PubKey, b.PubKey))
	})

	if cfg.raw {
		return printJSON(stdout, servers)
	}
	if len(servers) == 0 {
		fmt.Fprintln(stdout, "no announced servers")
		return nil
	}
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tTOOLS\tNPUB")
	for _, server := range servers {
		name, tools := oneLine(server.Name), "?"
		if name == "" {
			name = "(no name)"
		}
		if server.ToolCount != nil {
			tools = fmt.Sprint(*server.ToolCount)
		}
		fmt.Fprintf(table, "%s\t%s\t%s\n", name, tools, server.Npub)
	}
	return table.Flush()
}

// newest returns the newest event of each author that matches filter.
func newest(ctx context.Context, pool relay.Pool, relays []string, filter nostr.Filter) (map[nostr.PubKey]nostr.Event, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // ends the subscription
	events, err := pool.Subscribe(ctx, relays, filter)
	if err != nil {
		return nil, err
	}
	found := make(map[nostr.PubKey]nostr.Event)
	done := time.After(readTime)
	for {
		select {
		case evt, ok := <-events:
			if !ok {
				return nil, cmp.Or(ctx.Err(), errors.New("the relay pool was closed"))
			}
			// A relay can also send events that we did not ask for.
			if filter.Matches(evt) && evt.CreatedAt > found[evt.PubKey].CreatedAt {
				found[evt.PubKey] = evt
			}
		case <-done:
			return found, nil
		}
	}
}

// describeServer combines a server's announcement (kind 11316) with its list of tools (kind 11317).
// tools is empty when the relays do not have that list.
func describeServer(announcement, tools nostr.Event) announcedServer {
	tags := make([][]string, 0, len(announcement.Tags))
	for _, tag := range announcement.Tags {
		tags = append(tags, tag)
	}
	info := core.LearnServerInfo(tags)
	// The owner of a server chooses its name tag. The name in the content is the one of the software.
	var content struct {
		ServerInfo struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal([]byte(announcement.Content), &content); err == nil {
		info.Name = cmp.Or(info.Name, content.ServerInfo.Name)
	}

	server := announcedServer{
		PubKey:             announcement.PubKey.Hex(),
		Npub:               nip19.EncodeNpub(announcement.PubKey),
		Name:               info.Name,
		About:              info.About,
		Website:            info.Website,
		SupportsEncryption: core.HasFlagTag(tags, core.TagSupportEncryption),
		EventID:            announcement.ID.Hex(),
		CreatedAt:          int64(announcement.CreatedAt),
	}
	var list struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal([]byte(tools.Content), &list); err == nil && list.Tools != nil {
		count := len(list.Tools)
		server.ToolCount = &count
	}
	return server
}
