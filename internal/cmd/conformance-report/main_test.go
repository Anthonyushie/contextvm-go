package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The numbers in CONFORMANCE.md and README.md are right.
func TestSummaryIsUpToDate(t *testing.T) {
	text, err := readFile("../../../CONFORMANCE.md")
	if err != nil {
		t.Fatal(err)
	}
	milestones, err := countCases(text)
	if err != nil {
		t.Fatalf("countCases: %v", err)
	}
	for _, name := range []string{"CONFORMANCE.md", "README.md"} {
		var out strings.Builder
		if err := updateSummary("../../../"+name, formatSummary(milestones), false, &out); err != nil {
			t.Errorf("updateSummary: %v", err)
		} else if !strings.Contains(out.String(), "is up to date") {
			t.Errorf("the summary in %s is out of date; run: go run ./internal/cmd/conformance-report -w", name)
		}
	}
}

const (
	header  = "| TypeScript file | Case | Status | Go test | Notes |\n| --- | --- | --- | --- | --- |\n"
	example = "# Conformance\n\n" + summaryStart + "old numbers\n" + summaryEnd + "\n## Table format\n\n" + header +
		"\n## M1: client\n\nThe cases of `b/b.test.ts` are elsewhere.\n\n" + header +
		"| `a.test.ts` | one | passing | `TestOne` |  |\n| `a.test.ts` | later | passing | `TestTwo` | skip |\n" +
		"| `a.test.ts` | three | skip |  | reason |\n| `a.test.ts` | four | later |  |  |\n| `a.test.ts` | five | port |  |  |\n" +
		"\n## M2: server\n\n## Other\n\n| not | a | case |\n"
	exampleSummary = "" +
		"| Milestone  | Cases | Passing | Skipped | Later | To port |\n" +
		"| ---------- | ----: | ------: | ------: | ----: | ------: |\n" +
		"| M1: client |     5 |       2 |       1 |     1 |       1 |\n" +
		"| M2: server |     0 |       0 |       0 |     0 |       0 |\n" +
		"| Total      |     5 |       2 |       1 |     1 |       1 |\n"
)

func TestCountCases(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		want    []milestone
		wantErr string
	}{
		{name: "example", text: example, want: []milestone{{name: "M1: client", passing: 2, skipped: 1, later: 1, toPort: 1}, {name: "M2: server"}}},
		{name: "unknown status", text: "## M1\n| `a.test.ts` | one | done |  |  |", wantErr: `line 2 has the status "done"`},
		{name: "missing column", text: "## M1\n\n| `a.test.ts` | one | skip |  |", wantErr: "line 3 has 4 columns"},
		{name: "no milestone", text: "# Conformance\n", wantErr: "no milestone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := countCases(tt.text)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("countCases returned %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("countCases = %+v (%v), want %+v", got, err, tt.want)
			}
		})
	}
}

func TestReplaceSummaryNeedsBothLines(t *testing.T) {
	for _, text := range []string{"# Conformance\n", summaryStart, summaryEnd, summaryEnd + summaryStart} {
		if _, err := replaceSummary(text, exampleSummary); err == nil || !strings.Contains(err.Error(), "is missing") {
			t.Errorf("replaceSummary(%q) returned %v, want an error about the missing line", text, err)
		}
	}
}

func TestRun(t *testing.T) {
	dir := t.TempDir()
	file, readme, sdk := filepath.Join(dir, "CONFORMANCE.md"), filepath.Join(dir, "README.md"), filepath.Join(dir, "src")
	exampleReadme := "# Hello\n\n" + summaryStart + summaryEnd + "\nThe rest\n"
	for name, text := range map[string]string{
		file:                                   strings.ReplaceAll(example, "\n", "\r\n"), // as Git can write it on Windows
		readme:                                 exampleReadme,
		filepath.Join(sdk, "a.test.ts"):        "",
		filepath.Join(sdk, "a.ts"):             "",
		filepath.Join(sdk, "b", "b.test.ts"):   "",
		filepath.Join(sdk, "b", "new.test.ts"): "",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	updated, err := replaceSummary(example, exampleSummary)
	if err != nil {
		t.Fatalf("replaceSummary: %v", err)
	}
	updatedReadme, err := replaceSummary(exampleReadme, exampleSummary)
	if err != nil {
		t.Fatalf("replaceSummary: %v", err)
	}
	upToDate := exampleSummary + "\nThe summary in " + file + " is up to date.\nThe summary in " + readme + " is up to date.\n"
	list := "\n1 of the 3 test files in " + sdk + " are not mentioned yet:\n  b/new.test.ts\n"

	steps := []struct {
		name       string
		args       []string
		wantOut    string
		wantFile   string
		wantReadme string
		wantErr    string
	}{
		{
			name: "out of date",
			wantOut: exampleSummary + "\nThe summary in " + file + " is out of date. Run this again with -w.\n" +
				"The summary in " + readme + " is out of date. Run this again with -w.\n" + list,
			wantFile: example, wantReadme: exampleReadme,
		},
		{
			name: "write", args: []string{"-w"},
			wantOut:  exampleSummary + "\nUpdated the summary in " + file + ".\nUpdated the summary in " + readme + ".\n" + list,
			wantFile: updated, wantReadme: updatedReadme,
		},
		{name: "up to date", wantOut: upToDate + list, wantFile: updated, wantReadme: updatedReadme},
		{
			name: "no TypeScript SDK", args: []string{"-sdk", filepath.Join(dir, "missing")},
			wantOut: upToDate, wantFile: updated, wantReadme: updatedReadme, wantErr: "looking for TypeScript tests",
		},
		{name: "no file", args: []string{"-file", filepath.Join(dir, "missing.md")}, wantFile: updated, wantReadme: updatedReadme, wantErr: "missing.md"},
		{name: "extra argument", args: []string{"extra"}, wantFile: updated, wantReadme: updatedReadme, wantErr: `unknown argument "extra"`},
	}
	for _, step := range steps {
		var out strings.Builder
		err := run(append([]string{"-file", file, "-readme", readme, "-sdk", sdk}, step.args...), &out)
		if step.wantErr == "" && err != nil || step.wantErr != "" && (err == nil || !strings.Contains(err.Error(), step.wantErr)) {
			t.Errorf("%s: run returned %v, want %q", step.name, err, step.wantErr)
		}
		if out.String() != step.wantOut {
			t.Errorf("%s: the output is\n%s\nwant\n%s", step.name, out.String(), step.wantOut)
		}
		for name, want := range map[string]string{file: step.wantFile, readme: step.wantReadme} {
			if got, err := readFile(name); err != nil || got != want {
				t.Errorf("%s: %s has\n%s\n(%v), want\n%s", step.name, name, got, err, want)
			}
		}
	}
}
