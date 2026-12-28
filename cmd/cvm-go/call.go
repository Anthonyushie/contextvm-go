package main

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"flag"
	"fmt"
	"io"
	"iter"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Anthonyushie/contextvm-go/relay"
	"github.com/Anthonyushie/contextvm-go/transport"
)

const callUsage = `Usage: cvm-go call <server> [tool] [key=value ...] [flags]

Calls a tool of a remote server, an npub, nprofile or hex public key. Without a tool, it lists what the
server offers. For example:

  cvm-go call npub1... echo message=hello
  cvm-go call npub1... search 'filters={"kinds":[1],"limit":10}'

A value that is valid JSON is sent as JSON, and any other value as a string. To send the text 5 and not
the number, use 'key="5"'.
`

type callConfig struct {
	connection
	server    string
	tool      string // empty means to list what the server offers
	arguments map[string]any
	stateful  bool
	raw       bool
}

func parseCall(args []string) (callConfig, error) {
	var cfg callConfig
	var stateless bool
	flags := flag.NewFlagSet("call", flag.ContinueOnError)
	cfg.addFlags(flags, serverRelays)
	flags.BoolVar(&cfg.raw, "raw", false, "print the result as compact JSON")
	flags.BoolVar(&stateless, "stateless", false, "skip the MCP handshake with the server (the default)")
	flags.BoolVar(&cfg.stateful, "stateful", false, "do the MCP handshake with the server")
	others, after, err := parse(flags, callUsage, args)
	if err != nil {
		return cfg, err
	}
	if stateless && cfg.stateful {
		return cfg, usageError{errors.New("use either --stateless or --stateful")}
	}
	others = append(others, after...)
	if len(others) == 0 {
		return cfg, usageError{errors.New("want a server: an npub, nprofile or hex public key")}
	}
	cfg.server = others[0]
	if len(others) > 1 {
		cfg.tool = strings.TrimPrefix(others[1], "tool:") // cvmi allows this prefix
		if cfg.arguments, err = parseArguments(others[2:]); err != nil {
			return cfg, usageError{err}
		}
	}
	return cfg, nil
}

// call connects to the server, and calls a tool or lists what the server offers.
func call(ctx context.Context, cfg callConfig, pool relay.Pool, stdout io.Writer) error {
	options, err := cfg.clientOptions(ctx, pool, cfg.server)
	if err != nil {
		return err
	}
	options.Stateless = !cfg.stateful
	clientTransport, err := transport.NewClientTransport(options)
	if err != nil {
		return err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "cvm-go", Version: "0.1.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		return fmt.Errorf("connecting to the server: %w", err)
	}
	defer session.Close()

	if cfg.tool == "" {
		offers, err := listOffers(ctx, session)
		if err != nil {
			return err
		}
		if cfg.raw {
			return printJSON(stdout, offers)
		}
		info, _ := clientTransport.ServerInfo()
		if info.Name == "" && cfg.stateful && session.InitializeResult().ServerInfo != nil {
			info.Name = session.InitializeResult().ServerInfo.Name
		}
		if info.Name != "" {
			fmt.Fprintln(stdout, oneLine(info.Name))
		}
		if info.About != "" {
			fmt.Fprintln(stdout, oneLine(info.About))
		}
		offers.print(stdout)
		return nil
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: cfg.tool, Arguments: cfg.arguments})
	if err != nil {
		return fmt.Errorf("calling %s: %w", cfg.tool, err)
	}
	if cfg.raw {
		err = printJSON(stdout, result)
	} else {
		err = printResult(stdout, result)
	}
	if err == nil && result.IsError {
		err = fmt.Errorf("%s reported an error", cfg.tool)
	}
	return err
}

// offers is what a server offers. The names are the same as in the MCP results.
type offers struct {
	Tools             []*mcp.Tool             `json:"tools"`
	Resources         []*mcp.Resource         `json:"resources"`
	ResourceTemplates []*mcp.ResourceTemplate `json:"resourceTemplates"`
	Prompts           []*mcp.Prompt           `json:"prompts"`
}

func listOffers(ctx context.Context, session *mcp.ClientSession) (offers, error) {
	var all offers
	var err error
	if all.Tools, err = collect(session.Tools(ctx, nil)); err != nil {
		return all, fmt.Errorf("listing the tools: %w", err)
	}
	if all.Resources, err = collect(session.Resources(ctx, nil)); err != nil {
		return all, fmt.Errorf("listing the resources: %w", err)
	}
	if all.ResourceTemplates, err = collect(session.ResourceTemplates(ctx, nil)); err != nil {
		return all, fmt.Errorf("listing the resource templates: %w", err)
	}
	if all.Prompts, err = collect(session.Prompts(ctx, nil)); err != nil {
		return all, fmt.Errorf("listing the prompts: %w", err)
	}
	return all, nil
}

// collect returns all items of a list. The list is empty when the server does not know the method,
// because that means it has nothing of this kind.
func collect[T any](items iter.Seq2[T, error]) ([]T, error) {
	list := []T{} // not nil, so that it is [] in JSON
	for item, err := range items {
		var wireErr *jsonrpc.Error
		if errors.As(err, &wireErr) && wireErr.Code == jsonrpc.CodeMethodNotFound {
			return list, nil
		}
		if err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, nil
}

func (o offers) print(w io.Writer) {
	fmt.Fprintln(w, "tools:")
	for _, tool := range o.Tools {
		printItem(w, tool.Name+describeInput(tool.InputSchema), tool.Description)
	}
	if len(o.Tools) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	if len(o.Resources)+len(o.ResourceTemplates) > 0 {
		fmt.Fprintln(w, "resources:")
	}
	for _, resource := range o.Resources {
		printItem(w, resource.URI, resource.Description)
	}
	for _, template := range o.ResourceTemplates {
		printItem(w, template.URITemplate, template.Description)
	}
	if len(o.Prompts) > 0 {
		fmt.Fprintln(w, "prompts:")
	}
	for _, prompt := range o.Prompts {
		name := prompt.Name
		for _, argument := range prompt.Arguments {
			name += " " + argument.Name
			if !argument.Required {
				name += "?"
			}
		}
		printItem(w, name, prompt.Description)
	}
}

func printItem(w io.Writer, name, description string) {
	fmt.Fprint(w, "  ", oneLine(name))
	if description != "" {
		fmt.Fprint(w, ": ", oneLine(description))
	}
	fmt.Fprintln(w)
}

// describeInput lists the arguments of a tool, for example " city:string days?:integer". A question
// mark means that the argument is optional.
func describeInput(schema any) string {
	object, _ := schema.(map[string]any)
	properties, _ := object["properties"].(map[string]any)
	required, _ := object["required"].([]any)
	var text strings.Builder
	for _, name := range slices.Sorted(maps.Keys(properties)) {
		text.WriteString(" " + name)
		if !slices.Contains(required, any(name)) {
			text.WriteString("?")
		}
		property, _ := properties[name].(map[string]any)
		if kind, ok := property["type"].(string); ok {
			text.WriteString(":" + kind)
		}
	}
	return text.String()
}

// printResult prints text as it is, and any other content as JSON.
func printResult(w io.Writer, result *mcp.CallToolResult) error {
	if len(result.Content) == 0 && result.StructuredContent != nil {
		return printJSON(w, result.StructuredContent)
	}
	for _, item := range result.Content {
		if text, ok := item.(*mcp.TextContent); ok {
			fmt.Fprintln(w, text.Text)
			continue
		}
		if err := printJSON(w, item); err != nil {
			return err
		}
	}
	return nil
}

// printJSON prints value as one line of JSON.
func printJSON(w io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err == nil {
		data, err = jsontext.AppendFormat(nil, data) // Marshal writes < as \u003c, this undoes that
	}
	if err != nil {
		return fmt.Errorf("printing the result: %w", err)
	}
	_, err = fmt.Fprintf(w, "%s\n", data)
	return err
}

// oneLine makes text from a stranger safe to print in a list. It could have line breaks, or codes that
// change what the terminal shows.
func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, text)
}
