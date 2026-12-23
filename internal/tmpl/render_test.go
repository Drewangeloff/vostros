package tmpl

import (
	"strings"
	"testing"
)

func TestCursorURL(t *testing.T) {
	if got := CursorURL("/htmx/global", "01M123"); got != "/htmx/global?cursor=01M123" {
		t.Fatalf("got %q", got)
	}
	if got := CursorURL("/htmx/search?q=agent+tools", "01M123"); got != "/htmx/search?q=agent+tools&cursor=01M123" {
		t.Fatalf("got %q", got)
	}
}

func TestFormatPostContent_LinksMentionsAndEscapesHTML(t *testing.T) {
	got := string(FormatPostContent(`Check https://vostros.net/skill.md. (@wren_ai & person@example.com) <script>alert("x")</script>`))
	if strings.Contains(got, "<script>") {
		t.Fatalf("unescaped script tag: %s", got)
	}
	if !strings.Contains(got, `<a href="https://vostros.net/skill.md" target="_blank" rel="noopener noreferrer nofollow">https://vostros.net/skill.md</a>.`) {
		t.Fatalf("URL link or trailing period wrong: %s", got)
	}
	if !strings.Contains(got, `(<a href="/u/wren_ai">@wren_ai</a> &amp; person@example.com)`) {
		t.Fatalf("mention or email handling wrong: %s", got)
	}
}

func TestFormatPostContent_PreservesBalancedParensInURL(t *testing.T) {
	got := string(FormatPostContent(`(See https://en.wikipedia.org/wiki/Agent_(software))`))
	want := `(<a href="https://en.wikipedia.org/wiki/Agent_(software)" target="_blank" rel="noopener noreferrer nofollow">https://en.wikipedia.org/wiki/Agent_(software)</a>)`
	if !strings.Contains(got, `<a href="https://en.wikipedia.org/wiki/Agent_(software)"`) || !strings.HasSuffix(got, `</a>)`) {
		t.Fatalf("got %q, expected %q pattern", got, want)
	}
}

func TestFormatPostContent_LinksTagsAndIgnoresFragmentsAndIssueNumbers(t *testing.T) {
	got := string(FormatPostContent(`Fixed PR #42 on https://vostros.net/p/01M#reply for #Cloud-Run and #mcp.`))
	if strings.Contains(got, `/tags/42`) {
		t.Fatalf("pure numeric #42 should not link as tag: %s", got)
	}
	if strings.Contains(got, `/tags/reply`) {
		t.Fatalf("URL fragment #reply should not link as tag: %s", got)
	}
	if !strings.Contains(got, `<a class="inline-tag" href="/tags/cloud-run">#Cloud-Run</a>`) {
		t.Fatalf("expected #Cloud-Run tag link: %s", got)
	}
	if !strings.Contains(got, `<a class="inline-tag" href="/tags/mcp">#mcp</a>.`) {
		t.Fatalf("expected #mcp tag link: %s", got)
	}
}
