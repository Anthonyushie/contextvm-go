// Command conformance-report counts the cases in CONFORMANCE.md for each milestone, and lists the
// TypeScript test files that CONFORMANCE.md does not mention yet. Run it in the top folder of the
// repository:
//
//	go run ./internal/cmd/conformance-report
//
// With -w, it also writes the numbers to the summaries in CONFORMANCE.md and README.md.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The summary is between these two lines, in CONFORMANCE.md and in README.md.
const (
	summaryStart = "<!-- Written by: go run ./internal/cmd/conformance-report -w -->\n"
	summaryEnd   = "<!-- End of the summary -->\n"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "conformance-report:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("conformance-report", flag.ContinueOnError)
	file := flags.String("file", "CONFORMANCE.md", "the file with the tables")
	readme := flags.String("readme", "README.md", "another file with the summary")
	sdk := flags.String("sdk", "../contextvm-ts-sdk/src", "the source folder of the TypeScript SDK")
	write := flags.Bool("w", false, "write the numbers to the summary in both files")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unknown argument %q", flags.Arg(0))
	}

	text, err := readFile(*file)
	if err != nil {
		return err
	}
	milestones, err := countCases(text)
	if err != nil {
		return fmt.Errorf("reading %s: %w", *file, err)
	}
	summary := formatSummary(milestones)
	fmt.Fprintln(out, summary)
	for _, name := range []string{*file, *readme} {
		if err := updateSummary(name, summary, *write, out); err != nil {
			return err
		}
	}

	tests, err := findTests(*sdk)
	if err != nil {
		return fmt.Errorf("looking for TypeScript tests: %w", err)
	}
	missing := unmentioned(text, tests)
	fmt.Fprintf(out, "\n%d of the %d test files in %s are not mentioned yet:\n", len(missing), len(tests), *sdk)
	for _, test := range missing {
		fmt.Fprintln(out, "  "+test)
	}
	return nil
}

// updateSummary says whether the file has this summary, and with write it changes the file.
func updateSummary(name, summary string, write bool, out io.Writer) error {
	text, err := readFile(name)
	if err != nil {
		return err
	}
	updated, err := replaceSummary(text, summary)
	if err != nil {
		return fmt.Errorf("reading %s: %w", name, err)
	}
	switch {
	case updated == text:
		fmt.Fprintf(out, "The summary in %s is up to date.\n", name)
	case write:
		if err := os.WriteFile(name, []byte(updated), 0o644); err != nil {
			return fmt.Errorf("writing the summary: %w", err)
		}
		fmt.Fprintf(out, "Updated the summary in %s.\n", name)
	default:
		fmt.Fprintf(out, "The summary in %s is out of date. Run this again with -w.\n", name)
	}
	return nil
}

// readFile returns the text of a file with \n at the end of each line, also when Git wrote it with \r\n.
func readFile(name string) (string, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n"), nil
}

// milestone counts the cases in one section of CONFORMANCE.md.
type milestone struct {
	name                            string
	passing, skipped, later, toPort int
}

func (m milestone) total() int { return m.passing + m.skipped + m.later + m.toPort }

// countCases counts the table rows below each "## M..." heading by their status, the third column.
func countCases(text string) ([]milestone, error) {
	var milestones []milestone
	inMilestone := false
	for i, line := range strings.Split(text, "\n") {
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			inMilestone = strings.HasPrefix(heading, "M")
			if inMilestone {
				milestones = append(milestones, milestone{name: heading})
			}
			continue
		}
		isHeader := strings.HasPrefix(line, "| TypeScript file |") || strings.HasPrefix(line, "| --- |")
		if !inMilestone || !strings.HasPrefix(line, "|") || isHeader {
			continue
		}
		columns := strings.Split(strings.Trim(line, "|"), "|")
		if len(columns) != 5 {
			return nil, fmt.Errorf("line %d has %d columns, want 5", i+1, len(columns))
		}
		m := &milestones[len(milestones)-1]
		switch status := strings.TrimSpace(columns[2]); status {
		case "passing":
			m.passing++
		case "skip":
			m.skipped++
		case "later":
			m.later++
		case "port":
			m.toPort++
		default:
			return nil, fmt.Errorf("line %d has the status %q, want passing, skip, later or port", i+1, status)
		}
	}
	if len(milestones) == 0 {
		return nil, errors.New("there is no milestone")
	}
	return milestones, nil
}

// formatSummary returns the numbers as a Markdown table.
func formatSummary(milestones []milestone) string {
	total := milestone{name: "Total"}
	width := len("Milestone")
	for _, m := range milestones {
		total.passing += m.passing
		total.skipped += m.skipped
		total.later += m.later
		total.toPort += m.toPort
		width = max(width, len(m.name))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "| %-*s | Cases | Passing | Skipped | Later | To port |\n", width, "Milestone")
	fmt.Fprintf(&b, "| %s | ----: | ------: | ------: | ----: | ------: |\n", strings.Repeat("-", width))
	for _, m := range append(milestones, total) {
		fmt.Fprintf(&b, "| %-*s | %5d | %7d | %7d | %5d | %7d |\n", width, m.name, m.total(), m.passing, m.skipped, m.later, m.toPort)
	}
	return b.String()
}

// replaceSummary returns text with summary between the lines summaryStart and summaryEnd.
func replaceSummary(text, summary string) (string, error) {
	before, rest, ok := strings.Cut(text, summaryStart)
	if !ok {
		return "", fmt.Errorf("the line %q is missing", strings.TrimSpace(summaryStart))
	}
	_, after, ok := strings.Cut(rest, summaryEnd)
	if !ok {
		return "", fmt.Errorf("the line %q is missing", strings.TrimSpace(summaryEnd))
	}
	return before + summaryStart + "\n" + summary + "\n" + summaryEnd + after, nil
}

// findTests returns the TypeScript test files below dir, written as in CONFORMANCE.md.
func findTests(dir string) ([]string, error) {
	var tests []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".test.ts") {
			return nil
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		tests = append(tests, filepath.ToSlash(name))
		return nil
	})
	return tests, err
}

// unmentioned returns the tests whose name is nowhere in text.
func unmentioned(text string, tests []string) []string {
	var missing []string
	for _, test := range tests {
		if !strings.Contains(text, "`"+test+"`") {
			missing = append(missing, test)
		}
	}
	return missing
}
