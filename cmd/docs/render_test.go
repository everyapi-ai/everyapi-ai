package docs

import (
	"strings"
	"testing"

	"github.com/everyapi-ai/everyapi-ai/v3/internal/i18n"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/style"
	"github.com/everyapi-ai/everyapi-ai/v3/internal/styletest"
	"github.com/muesli/termenv"
)

// unstyled pins lipgloss to the Ascii profile, which is what a piped `everyapi docs api > file` gets. Rendering is asserted against plain text so the expectations stay readable and don't encode ANSI byte sequences.
func unstyled(t *testing.T) {
	t.Helper()
	styletest.WithColorProfile(t, termenv.Ascii)
}

func TestRenderHeadingsDropTheirHashes(t *testing.T) {
	unstyled(t)
	got := render("# Title\n\n## Section\n\n### Detail\n", 60)
	for _, want := range []string{"Title", "Section", "Detail"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing heading %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "#") {
		t.Errorf("heading hashes survived rendering:\n%s", got)
	}
}

// TestRenderCodeBlockIsVerbatim is the rule that matters most for a docs command: a reader is about to copy that line into a shell. Indentation is added, nothing else may change — no wrapping, no inline markup, no backtick stripping.
func TestRenderCodeBlockIsVerbatim(t *testing.T) {
	unstyled(t)
	src := "```\neveryapi token create --name a-very-long-name --quota 1000000 --group byteplus\n```\n"
	got := render(src, 40)
	want := blockIndent + "everyapi token create --name a-very-long-name --quota 1000000 --group byteplus"
	if !strings.Contains(got, want) {
		t.Errorf("code line was altered.\ngot:\n%s\nwant to contain:\n%s", got, want)
	}
	if strings.Contains(got, "```") {
		t.Errorf("fence markers survived:\n%s", got)
	}
}

func TestRenderWrapsProseToWidth(t *testing.T) {
	unstyled(t)
	src := strings.Repeat("word ", 60)
	for _, line := range strings.Split(render(src, 40), "\n") {
		if style.Width(line) > 40 {
			t.Errorf("line is %d columns, want <= 40: %q", style.Width(line), line)
		}
	}
}

// TestRenderNeverSplitsAMarkedSpan is why wrap() operates on rendered atoms rather than on words. Splitting `everyapi token switch` at a space would leave a line ending in a lone backtick on an unstyled terminal — visible nonsense the reader would try to type.
func TestRenderNeverSplitsAMarkedSpan(t *testing.T) {
	unstyled(t)
	got := render("aaaa bbbb cccc `everyapi token switch` dddd\n", 24)
	if !strings.Contains(got, "`everyapi token switch`") {
		t.Errorf("code span was split across lines:\n%s", got)
	}
	for _, line := range strings.Split(got, "\n") {
		if n := strings.Count(line, "`"); n%2 != 0 {
			t.Errorf("line has an unbalanced backtick: %q", line)
		}
	}
}

// TestInlineCodeKeepsBackticksOnlyWhenUnstyled: bold carries the distinction where there is bold, and the backticks carry it where there is not. Dropping them in both cases would erase the only signal that --api-base is a flag.
func TestInlineCodeKeepsBackticksOnlyWhenUnstyled(t *testing.T) {
	unstyled(t)
	if got := inline("pass `--api-base` to it"); !strings.Contains(got, "`--api-base`") {
		t.Errorf("unstyled inline code lost its backticks: %q", got)
	}
	styletest.WithColorProfile(t, termenv.TrueColor)
	got := inline("pass `--api-base` to it")
	if strings.Contains(got, "`") {
		t.Errorf("styled inline code kept its backticks: %q", got)
	}
	if !strings.Contains(got, "--api-base") {
		t.Errorf("styled inline code lost its text: %q", got)
	}
}

func TestRenderBoldMarkersAreConsumed(t *testing.T) {
	unstyled(t)
	got := render("this is **important** text\n", 60)
	if strings.Contains(got, "**") {
		t.Errorf("bold markers survived:\n%s", got)
	}
	if !strings.Contains(got, "important") {
		t.Errorf("bold text was dropped:\n%s", got)
	}
}

func TestRenderBullets(t *testing.T) {
	unstyled(t)
	got := render("- first item\n- second item\n", 60)
	if strings.Count(got, "•") != 2 {
		t.Errorf("want two bullets:\n%s", got)
	}
	if strings.Contains(got, "- first") {
		t.Errorf("dash marker survived:\n%s", got)
	}
}

// TestRenderBulletContinuationAligns keeps a wrapped list item hanging under its own text rather than under the bullet, so the list structure survives narrow terminals.
func TestRenderBulletContinuationAligns(t *testing.T) {
	unstyled(t)
	lines := strings.Split(strings.TrimRight(render("- "+strings.Repeat("word ", 20)+"\n", 30), "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected the item to wrap:\n%v", lines)
	}
	for _, l := range lines[1:] {
		if !strings.HasPrefix(l, "  ") {
			t.Errorf("continuation %q is not indented under the item text", l)
		}
	}
}

func TestRenderTableAlignsAndDropsTheSeparator(t *testing.T) {
	unstyled(t)
	got := render("| A | Long header |\n| --- | --- |\n| x | y |\n", 80)
	if strings.Contains(got, "|") {
		t.Errorf("pipes survived:\n%s", got)
	}
	if strings.Contains(got, "---") {
		t.Errorf("separator row survived:\n%s", got)
	}
	var body string
	for _, l := range strings.Split(got, "\n") {
		if strings.Contains(l, "x") {
			body = l
		}
	}
	// "A" is padded to the width of "Long header"'s column neighbour, so the y column starts where "Long header" does.
	header := ""
	for _, l := range strings.Split(got, "\n") {
		if strings.Contains(l, "Long header") {
			header = l
		}
	}
	if header == "" || body == "" {
		t.Fatalf("missing header or body row:\n%s", got)
	}
	if strings.Index(header, "Long header") != strings.Index(body, "y") {
		t.Errorf("columns are not aligned:\n%q\n%q", header, body)
	}
}

func TestRenderRule(t *testing.T) {
	unstyled(t)
	got := render("above\n\n---\n\nbelow\n", 20)
	if !strings.Contains(got, strings.Repeat("─", 20)) {
		t.Errorf("horizontal rule not rendered at width:\n%s", got)
	}
}

func TestRenderBlockquote(t *testing.T) {
	unstyled(t)
	got := render("> careful here\n", 60)
	if !strings.Contains(got, "│ careful here") {
		t.Errorf("blockquote marker missing:\n%s", got)
	}
}

func TestParseLink(t *testing.T) {
	t.Parallel()
	text, url, n, ok := parseLink("[docs](https://everyapi.ai/) rest")
	if !ok {
		t.Fatal("did not parse a well-formed link")
	}
	if text != "docs" || url != "https://everyapi.ai/" {
		t.Errorf("text=%q url=%q", text, url)
	}
	if n != len("[docs](https://everyapi.ai/)") {
		t.Errorf("consumed %d bytes", n)
	}
	// A bare bracket is not a link and must fall through as literal text.
	if _, _, _, ok := parseLink("[not a link] here"); ok {
		t.Error("parsed a non-link as a link")
	}
}

func TestRenderLinkKeepsTheURL(t *testing.T) {
	unstyled(t)
	got := render("see [the site](https://everyapi.ai)\n", 80)
	if !strings.Contains(got, "https://everyapi.ai") {
		t.Errorf("URL was dropped — a terminal has no click target:\n%s", got)
	}
	// A link whose text is the URL renders once, not twice.
	if strings.Count(render("[https://everyapi.ai](https://everyapi.ai)\n", 80), "https://everyapi.ai") != 1 {
		t.Error("a self-titled link rendered its URL twice")
	}
}

func TestBulletPrefix(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"- item":               "- ",
		"  * item":             "* ",
		"1. item":              "1. ",
		"12. item":             "12. ",
		"**bold** at line":     "",
		"not a list":           "",
		"-no space after dash": "",
	}
	for in, want := range cases {
		if got := bulletPrefix(in); got != want {
			t.Errorf("bulletPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestEveryTopicRendersWithoutMarkupLeaking is the end-to-end guard: every shipped page, at a narrow measure, must come out with no stray heading hashes, fences, pipes, or bold markers. It is what catches a new page written in a construct the renderer does not handle.
func TestEveryTopicRendersWithoutMarkupLeaking(t *testing.T) {
	unstyled(t)
	for _, top := range everyLanguageTopics(t) {
		out := render(top.Body, 60)
		for _, bad := range []string{"```", "**", "| ---"} {
			if strings.Contains(out, bad) {
				t.Errorf("%s: %q leaked into rendered output", top.Slug, bad)
			}
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "#") {
				t.Errorf("%s: unrendered heading %q", top.Slug, line)
			}
		}
	}
}

// TestEveryTopicFitsTheFallbackMeasure guards the one class of layout defect the renderer cannot fix for you. Prose wraps and tables are re-aligned, but a fenced code block is emitted verbatim by design — so an over-wide command line in a topic soft-wraps in the reader's terminal and the block stops looking like a block. fallbackWidth is the measure a piped or non-TTY run gets, and the narrowest a real terminal is likely to be.
func TestEveryTopicFitsTheFallbackMeasure(t *testing.T) {
	unstyled(t)
	for _, top := range everyLanguageTopics(t) {
		for _, line := range strings.Split(render(top.Body, fallbackWidth), "\n") {
			if w := style.Width(line); w > fallbackWidth {
				t.Errorf("%s: line is %d columns, want <= %d — shorten the code block or table row:\n%s",
					top.Slug, w, fallbackWidth, line)
			}
		}
	}
}

func TestTerminalWidthIsClamped(t *testing.T) {
	t.Parallel()
	// In `go test` stdout is not a terminal, so this exercises the non-TTY path.
	w := terminalWidth()
	if w < minRenderWidth || w > maxRenderWidth {
		t.Errorf("terminalWidth() = %d, outside [%d, %d]", w, minRenderWidth, maxRenderWidth)
	}
}

// everyLanguageTopics is the English handbook plus every translated page, so the layout guards cover what a reader in any language actually sees. A translated page is reported as <lang>/<slug>.
func everyLanguageTopics(t *testing.T) []Topic {
	t.Helper()
	all, err := topicsIn(i18n.LangEn)
	if err != nil {
		t.Fatalf("topics: %v", err)
	}
	for _, lang := range translatedLanguages(t) {
		for _, slug := range translatedSlugs(t, lang) {
			raw, err := topicFS.ReadFile("topics/" + lang + "/" + slug + ".md")
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, Topic{Slug: lang + "/" + slug, Body: string(raw)})
		}
	}
	return all
}

func TestRenderWrapsCJKBetweenCharactersWithoutSpaces(t *testing.T) {
	unstyled(t)
	text := strings.Repeat("提交任务后等待完成并保存图片", 6)
	out := render(text+" `everyapi image mj` 继续。\n", 40)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) < 3 {
		t.Fatalf("a long CJK paragraph must wrap, got %d line(s):\n%s", len(lines), out)
	}
	for _, line := range lines {
		if w := style.Width(line); w > 40 {
			t.Errorf("line is %d columns, want <= 40: %q", w, line)
		}
	}
	joined := strings.Join(lines, "")
	if strings.Contains(joined, "提 交") || !strings.Contains(joined, "提交任务后等待完成并保存图片") {
		t.Errorf("wrapping must not insert spaces between CJK characters:\n%s", out)
	}
	if !strings.Contains(out, "`everyapi image mj`") {
		t.Errorf("inline code beside CJK must stay one unbroken span:\n%s", out)
	}
	if strings.Contains(out, "\x00") {
		t.Errorf("glue marker leaked into the output")
	}
}

func TestRenderKeepsClosingPunctuationOffTheLineStart(t *testing.T) {
	unstyled(t)
	// Sized so the full-width colon after the code span lands exactly at the wrap point.
	for width := 20; width <= 40; width++ {
		out := render("前面的说明文字 `errors`：后面还有更多的说明文字需要换行显示。\n", width)
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "：") || strings.HasPrefix(line, "。") {
				t.Fatalf("width %d: line starts with closing punctuation:\n%s", width, out)
			}
		}
	}
}
