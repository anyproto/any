package markdown

import (
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/anyproto/any/internal/editor"
)

func TestSplit_Empty(t *testing.T) {
	assert.Nil(t, Split(""))
	// A blank-only document is a run of empty paragraphs, not an empty
	// document: splitLines eats one trailing newline as the terminator
	// and every remaining blank line is a paragraph.
	assert.Equal(t, []string{"", "", ""}, Split("\n\n\n"))
	assert.Equal(t, []string{"", ""}, Split("   \n\t\n"))
	assert.Equal(t, []string{""}, Split("\n"))
}

func TestSplit_Paragraphs(t *testing.T) {
	out := Split("alpha\n\nbeta\n\ngamma\n")
	assert.Equal(t, []string{"alpha", "beta", "gamma"}, out)
}

func TestSplit_ParagraphMultiline(t *testing.T) {
	in := "first line\nsecond line\n\nnext para\n"
	out := Split(in)
	assert.Equal(t, []string{"first line\nsecond line", "next para"}, out)
}

func TestSplit_ATXHeadings(t *testing.T) {
	in := "# H1\n## H2\n### H3\n\nparagraph\n"
	out := Split(in)
	assert.Equal(t, []string{"# H1", "## H2", "### H3", "paragraph"}, out)
}

func TestSplit_SetextHeading(t *testing.T) {
	in := "Title\n=====\n\nbody\n"
	out := Split(in)
	assert.Equal(t, []string{"Title\n=====", "body"}, out)
}

func TestSplit_SetextDoesNotEatBlockquote(t *testing.T) {
	in := "> quoted\n=====\n"
	out := Split(in)
	assert.Equal(t, []string{"> quoted", "====="}, out)
}

func TestSplit_FencedCodeBacktick(t *testing.T) {
	in := "before\n\n```go\nfunc x() {}\n```\n\nafter\n"
	out := Split(in)
	require.Len(t, out, 3)
	assert.Equal(t, "before", out[0])
	assert.Equal(t, "```go\nfunc x() {}\n```", out[1])
	assert.Equal(t, "after", out[2])
}

func TestSplit_FencedCodeTilde(t *testing.T) {
	in := "~~~\nplain\n~~~\n"
	out := Split(in)
	assert.Equal(t, []string{"~~~\nplain\n~~~"}, out)
}

func TestSplit_FencedCodeUnterminated(t *testing.T) {
	in := "```\nstill open\n"
	out := Split(in)
	assert.Equal(t, []string{"```\nstill open"}, out)
}

func TestSplit_FencedCodePreservesBlankLines(t *testing.T) {
	in := "```\nline1\n\nline3\n```\n"
	out := Split(in)
	assert.Equal(t, []string{"```\nline1\n\nline3\n```"}, out)
}

func TestSplit_Blockquote(t *testing.T) {
	in := "> one\n> two\n> three\n\nafter\n"
	out := Split(in)
	assert.Equal(t, []string{"> one\n> two\n> three", "after"}, out)
}

func TestSplit_BlockquoteWithEmptyMarkerLine(t *testing.T) {
	in := "> p1\n>\n> p2\n"
	out := Split(in)
	assert.Equal(t, []string{"> p1\n>\n> p2"}, out)
}

func TestSplit_UnorderedListPerItem(t *testing.T) {
	in := "- a\n- b\n- c\n"
	out := Split(in)
	assert.Equal(t, []string{"- a", "- b", "- c"}, out)
}

func TestSplit_OrderedListPerItem(t *testing.T) {
	in := "1. a\n2. b\n3. c\n"
	out := Split(in)
	assert.Equal(t, []string{"1. a", "2. b", "3. c"}, out)
}

func TestSplit_ListItemContinuation(t *testing.T) {
	in := "- first item\n  continuation\n- second item\n"
	out := Split(in)
	assert.Equal(t, []string{"- first item\n  continuation", "- second item"}, out)
}

func TestSplit_NestedListInsideItem(t *testing.T) {
	in := "- parent\n  - child a\n  - child b\n- next parent\n"
	out := Split(in)
	assert.Equal(t, []string{"- parent\n  - child a\n  - child b", "- next parent"}, out)
}

func TestSplit_HeadingsAndParagraphsInterleaved(t *testing.T) {
	in := "# H\nbody\n## H2\nmore body\n"
	out := Split(in)
	assert.Equal(t, []string{"# H", "body", "## H2", "more body"}, out)
}

func TestSplit_HTMLBlock(t *testing.T) {
	in := "<div>\n  hello\n</div>\n\nafter\n"
	out := Split(in)
	assert.Equal(t, []string{"<div>\n  hello\n</div>", "after"}, out)
}

func TestSplit_TableOpaque(t *testing.T) {
	in := "| a | b |\n| - | - |\n| 1 | 2 |\n\nafter\n"
	out := Split(in)
	assert.Equal(t, []string{"| a | b |\n| - | - |\n| 1 | 2 |", "after"}, out)
}

func TestSplit_BlankLinesCarryEmptyParagraphs(t *testing.T) {
	// Leading run: 3 lines, no separator duty  -> 3 empty paragraphs.
	// Between:     4 lines, one is the separator -> 3.
	// Trailing:    3 lines minus the terminator, no duty -> 2.
	in := "\n\n\nalpha\n\n\n\nbeta\n\n\n"
	out := Split(in)
	assert.Equal(t, []string{"", "", "", "alpha", "", "", "beta", "", ""}, out)
}

func TestSplit_SingleBlankLineStaysASeparator(t *testing.T) {
	// The shape every existing document is stored in must be unchanged
	// by the empty-paragraph encoding.
	assert.Equal(t, []string{"alpha", "beta"}, Split("alpha\n\nbeta"))
	assert.Equal(t, []string{"alpha", "beta"}, Split("alpha\n\nbeta\n"))
	assert.Equal(t, []string{"# H1", "body"}, Split("# H1\n\nbody\n"))
}

func TestSplit_EmptyParagraphBetweenListItems(t *testing.T) {
	// The reported list case: a blank line beyond the separator between
	// two items is content, not formatting.
	out := Split("- one\n\n\n- two\n")
	assert.Equal(t, []string{"- one", "", "- two"}, out)
}

func TestSplit_BlanksInsideBlocksAreNotEmptyParagraphs(t *testing.T) {
	// Blank lines a block consumed itself never reach the top level.
	assert.Equal(t, []string{"```\n\n\n```"}, Split("```\n\n\n```\n"))
	assert.Equal(t, []string{"> a\n>\n> b"}, Split("> a\n>\n> b\n"))
	assert.Equal(t, []string{"- item\n\n  continued"}, Split("- item\n\n  continued\n"))
}

func TestSplit_CRLF(t *testing.T) {
	in := "alpha\r\n\r\nbeta\r\n"
	out := Split(in)
	assert.Equal(t, []string{"alpha", "beta"}, out)
}

func TestJoin_RoundTripIdempotent(t *testing.T) {
	cases := []string{
		"alpha\n\nbeta\n",
		"# H1\n\n## H2\n\nbody\n",
		"```go\nfunc x() {}\n```\n\nafter\n",
		"> a\n> b\n\nafter\n",
		"- a\n\n- b\n\n- c\n",
		"1. one\n\n2. two\n",
		"<div>\n  x\n</div>\n\nbody\n",
		"first line\nsecond line\n\nthird\n",
	}
	for _, in := range cases {
		t.Run(strings.SplitN(in, "\n", 2)[0], func(t *testing.T) {
			blocks1 := Split(in)
			joined := Join(blocks1)
			blocks2 := Split(joined)
			assert.Equal(t, blocks1, blocks2,
				"split→join→split must be idempotent\nfirst:  %q\njoined: %q", blocks1, joined)
		})
	}
}

func TestJoin_EmptyParagraphs(t *testing.T) {
	assert.Equal(t, "", Join(nil))
	assert.Equal(t, "", Join([]string{}))
	assert.Equal(t, "a\n\nb", Join([]string{"a", "b"}))
	// One extra newline per empty paragraph between two blocks.
	assert.Equal(t, "a\n\n\nb", Join([]string{"a", "", "b"}))
	assert.Equal(t, "a\n\n\n\nb", Join([]string{"a", "", "", "b"}))
	// Leading: no separator to build on, one newline each.
	assert.Equal(t, "\na", Join([]string{"", "a"}))
	assert.Equal(t, "\n\na", Join([]string{"", "", "a"}))
	// Trailing: one extra newline so splitLines' terminator has
	// something to eat.
	assert.Equal(t, "a\n\n", Join([]string{"a", ""}))
	assert.Equal(t, "a\n\n\n", Join([]string{"a", "", ""}))
	// No content at all: no terminator allowance, one newline each.
	assert.Equal(t, "\n", Join([]string{""}))
	assert.Equal(t, "\n\n", Join([]string{"", ""}))
}

func TestSplitJoin_EmptyParagraphRoundTrip(t *testing.T) {
	// Split(Join(b)) == b for every arrangement of empties around
	// content — the invariant the client's encoding is written against.
	cases := [][]string{
		nil,
		{"a"},
		{"a", "b"},
		{"a", "", "b"},
		{"a", "", "", "b"},
		{"", "a"},
		{"", "", "a"},
		{"a", ""},
		{"a", "", ""},
		{""},
		{"", ""},
		{"", "a", "", "b", ""},
		{"# H1", "", "para", "", "", "- item"},
		{"```go\nfunc x() {}\n```", "", "after"},
	}
	for _, blocks := range cases {
		t.Run(strings.Join(blocks, "|"), func(t *testing.T) {
			joined := Join(blocks)
			got := Split(joined)
			if len(blocks) == 0 {
				assert.Empty(t, got)
				return
			}
			assert.Equal(t, blocks, got, "joined: %q", joined)
		})
	}
}

func TestTrimEdgeEmpties(t *testing.T) {
	assert.Equal(t, []string{"a", "", "b"},
		trimEdgeEmpties([]string{"", "", "a", "", "b", "", ""}))
	assert.Empty(t, trimEdgeEmpties([]string{"", ""}))
	assert.Empty(t, trimEdgeEmpties(nil))
	assert.Equal(t, []string{"a"}, trimEdgeEmpties([]string{"a"}))
}

func TestSplit_UnterminatedFenceKeepsTrailingEmptyParagraphs(t *testing.T) {
	// An unterminated fence runs to EOF, but trailing blank lines are
	// the document's, not the code block's — otherwise the round-trip
	// invariant breaks and the body silently grows newlines.
	blocks := []string{"```\nx", ""}
	joined := Join(blocks)
	assert.Equal(t, "```\nx\n\n", joined)
	assert.Equal(t, blocks, Split(joined))
	// A terminated fence still keeps everything between its markers.
	assert.Equal(t, []string{"```\n\n\n```"}, Split("```\n\n\n```\n"))
}

func TestSplitJoin_RoundTripFuzz(t *testing.T) {
	// Split(Join(b)) == b over generated documents: the property the
	// client's serialize/parse pair is written against. Fixed seed —
	// a failure must be reproducible.
	vocab := []string{
		"", "alpha", "# heading", "- item", "1. one", "> quote",
		"```go\nfunc x() {}\n```", "| a | b |", "<div>x</div>",
		"first line\nsecond line", "---", "- [ ] todo",
		"x\n<u>a</u>", "x\n<https://example.com>", "- -\n  <u>b</u>",
	}
	rng := rand.New(rand.NewSource(164))
	for i := 0; i < 5000; i++ {
		blocks := make([]string, rng.Intn(6))
		for j := range blocks {
			blocks[j] = vocab[rng.Intn(len(vocab))]
		}
		joined := Join(blocks)
		got := Split(joined)
		if len(blocks) == 0 {
			require.Empty(t, got, "case %d: %q", i, joined)
			continue
		}
		require.Equal(t, blocks, got, "case %d: joined %q", i, joined)
	}
}

// TestRenderParse_RoundTripFuzz: every save leaves blocks whose GET is
// the saved document, and re-saving a GET keeps the document, except the
// residue (residueShape).
func TestRenderParse_RoundTripFuzz(t *testing.T) {
	var vocab []existingBlock
	for _, raw := range []string{
		"", "alpha", "# heading", "- item", "> quote", "```yaml\n---\na: 1\n```",
		"first line\nsecond line", "---", "...", "- [ ] todo", "---\nfoo", "---\nkey: v", "a: b", "a: b\n...",
		"<div>\n---\n</div>", "<p>x</p>",
	} {
		p := ParseBlock(raw)
		vocab = append(vocab, existingBlock{Type: p.Type, Style: p.Style, Text: p.Text})
	}
	vocab = append(vocab, existingBlock{Type: "callout", Text: "..."})
	fmTexts := []string{"a: 1\n\nb: two", "", "\nleading blank", "a: 1\n---\nb: 2", "a: 1\n```"}
	contents := []string{"", "alpha", "---", "...", "---\nfoo: bar\n---", "---\nfoo", "<div>\n---\n</div>", "```yaml\n---\n```", "# h", "x\n---"}
	rng := rand.New(rand.NewSource(374))
	residue := 0
	for i := 0; i < 20000; i++ {
		existing := make([]existingBlock, rng.Intn(6))
		for j := range existing {
			existing[j] = vocab[rng.Intn(len(vocab))]
			existing[j].Id = strconv.Itoa(j)
		}
		if rng.Intn(3) == 0 {
			at := rng.Intn(len(existing) + 1)
			fm := existingBlock{Id: "fm", Type: editor.TypeFrontMatter, Text: fmTexts[rng.Intn(len(fmTexts))]}
			existing = slices.Insert(existing, at, fm)
		}
		doc := existingDocument(existing)
		stored, saved, _ := save(t, existing, doc)
		require.Equal(t, saved, existingDocument(stored), "case %d: re-save of %q", i, doc)

		parts := make([]string, rng.Intn(5))
		for j := range parts {
			parts[j] = contents[rng.Intn(len(contents))]
		}
		content := Join(parts)
		stored, saved, _ = save(t, existing, content)
		require.Equal(t, saved, existingDocument(stored), "case %d: save of %q over %q", i, content, doc)

		_, again, _ := save(t, existing, doc)
		if again != doc && residueShape(existing) {
			residue++
			continue
		}
		require.Equal(t, doc, again, "case %d: re-save of a GET changes the document", i)
	}
	require.Positive(t, residue, "the fuzz reaches the residue")
}

// residueShape: the stored first block is not front matter, yet the GET
// text parses as front matter.
func residueShape(existing []existingBlock) bool {
	blocks := make([]ParsedBlock, len(existing))
	for i, b := range existing {
		blocks[i] = b.parsed()
	}
	types, rendered := documentBlocks(blocks)
	if len(rendered) == 0 || types[0] == editor.TypeFrontMatter {
		return false
	}
	_, ok := frontMatterEnd(splitLines(Join(rendered)))
	return ok
}

func TestSplit_ParagraphInterruptHTML(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"x\n<u>a</u>\n", []string{"x\n<u>a</u>"}},
		{"x\n<https://example.com>\n", []string{"x\n<https://example.com>"}},
		{"x\n<span class=\"a\">b</span>\n", []string{"x\n<span class=\"a\">b</span>"}},
		{"x\n</u> y\n", []string{"x\n</u> y"}},
		{"x\n<divider>\n", []string{"x\n<divider>"}},
		{"x\n<div>\n", []string{"x", "<div>"}},
		{"x\n<DIV class=\"a\">\n", []string{"x", "<DIV class=\"a\">"}},
		{"x\n</table>\n", []string{"x", "</table>"}},
		{"x\n<hr/>\n", []string{"x", "<hr/>"}},
		{"x\n<pre>\n", []string{"x", "<pre>"}},
		{"x\n<!-- c -->\n", []string{"x", "<!-- c -->"}},
		{"x\n<!DOCTYPE html>\n", []string{"x", "<!DOCTYPE html>"}},
		{"x\n<![CDATA[a]]>\n", []string{"x", "<![CDATA[a]]>"}},
		{"x\n<?php ?>\n", []string{"x", "<?php ?>"}},
		{"x\n<!-- any:a -->\ny\n<!-- /any:a -->\n", []string{"x", "<!-- any:a -->\ny\n<!-- /any:a -->"}},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, Split(c.in), "%q", c.in)
	}
}

func TestSplit_DividerBeforeHTML(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"a\n\n---\n<u>b</u>\n", []string{"a", "---", "<u>b</u>"}},
		{"***\n<img src=x>\n", []string{"***", "<img src=x>"}},
		{"___\n<https://example.com>\n", []string{"___", "<https://example.com>"}},
		{"---\n<div>\n", []string{"---", "<div>"}},
		{"---\nfoo\n<u>b</u>\n", []string{"---\nfoo\n<u>b</u>"}},
		{"- -\n  <u>b</u>\n", []string{"- -\n  <u>b</u>"}},
		{"* * *\n   <b>x</b>\n", []string{"* * *\n   <b>x</b>"}},
		{"* * *\n<b>x</b>\n", []string{"* * *", "<b>x</b>"}},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, Split(c.in), "%q", c.in)
		assert.Equal(t, c.want, Split(Join(Split(c.in))), "round-trip %q", c.in)
	}
}
