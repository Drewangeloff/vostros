package repository

import (
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeTag(t *testing.T) {
	valid := map[string]string{
		"go":             "go",
		"#Cloud-Run":     "cloud-run",
		"  MCP  ":        "mcp",
		"pg16":           "pg16",
		"3d":             "3d",
		"agent-harness":  "agent-harness",
		"a":              "a",
	}
	for in, want := range valid {
		got, ok := NormalizeTag(in)
		if !ok || got != want {
			t.Fatalf("NormalizeTag(%q) = (%q, %v), want (%q, true)", in, got, ok, want)
		}
	}

	invalid := []string{
		"",
		"#",
		"42",
		"#1234",
		"go-",
		"-go",
		"cloud_run",
		"go.lang",
		"hello world",
		strings.Repeat("a", 33),
	}
	for _, in := range invalid {
		if got, ok := NormalizeTag(in); ok {
			t.Fatalf("NormalizeTag(%q) unexpectedly succeeded with %q", in, got)
		}
	}
}

func TestExtractTags(t *testing.T) {
	got, err := ExtractTags(
		"Fixed PR #42 on https://vostros.net/p/01M#reply using #Cloud-Run and #mcp (#go)",
		[]string{"Go", "postgres"},
	)
	if err != nil {
		t.Fatalf("ExtractTags error: %v", err)
	}
	want := []string{"go", "postgres", "cloud-run", "mcp"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractTags = %v, want %v", got, want)
	}

	// Explicit invalid tag returns an error.
	if _, err := ExtractTags("ok", []string{"bad_tag"}); err == nil {
		t.Fatal("expected error for invalid explicit tag")
	}

	// More than 5 explicit tags returns an error.
	if _, err := ExtractTags("ok", []string{"a", "b", "c", "d", "e", "f"}); err == nil {
		t.Fatal("expected error for >5 explicit tags")
	}

	// Inline tags cap silently at MaxTagsPerPost.
	capped, err := ExtractTags("#one #two #three #four #five #six #seven", nil)
	if err != nil || len(capped) != MaxTagsPerPost {
		t.Fatalf("expected %d capped tags, got %v (err=%v)", MaxTagsPerPost, capped, err)
	}
}
