package web

import (
	"bytes"
	"html/template"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/util"
)

// rulesMarkdown renders house-rules source as a CommonMark subset: headings,
// emphasis, lists, code spans, and quotes. Raw HTML is escaped to literal
// text and links and images collapse to their visible text, so admin-authored
// rules can never inject live markup into guest pages. Single newlines become
// <br> so plain-text rules keep the line breaks their author typed.
var rulesMarkdown = goldmark.New(
	goldmark.WithRendererOptions(
		html.WithHardWraps(),
		renderer.WithNodeRenderers(util.Prioritized(rulesRenderer{}, 100)),
	),
)

// rulesRenderer overrides the HTML renderer (priority 1000) for the node
// kinds whose default output is unsafe or out of scope here. Lower priority
// registers later and wins for the kinds it claims.
type rulesRenderer struct{}

func (rulesRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindHTMLBlock, renderEscapedSource)
	reg.Register(ast.KindRawHTML, renderEscapedSource)
	reg.Register(ast.KindAutoLink, renderEscapedLabel)
	reg.Register(ast.KindLink, renderInnerText)
	reg.Register(ast.KindImage, renderInnerText)
}

// renderEscapedSource writes the node's original source escaped, so typed
// HTML shows up as the literal text the admin entered. Inline tags arrive as
// RawHTML segment lists; whole blocks arrive as HTMLBlock segments.
func renderEscapedSource(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	switch node := n.(type) {
	case *ast.HTMLBlock:
		segs := node.Lines()
		for i := 0; i < segs.Len(); i++ {
			seg := segs.At(i)
			if _, err := w.Write(util.EscapeHTML(seg.Value(source))); err != nil {
				return ast.WalkSkipChildren, err
			}
		}
	case *ast.RawHTML:
		for i := 0; i < node.Segments.Len(); i++ {
			seg := node.Segments.At(i)
			if _, err := w.Write(util.EscapeHTML(seg.Value(source))); err != nil {
				return ast.WalkSkipChildren, err
			}
		}
	}
	return ast.WalkSkipChildren, nil
}

// renderEscapedLabel writes an autolink's URL as escaped plain text.
func renderEscapedLabel(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	link, ok := n.(*ast.AutoLink)
	if !ok {
		return ast.WalkSkipChildren, nil
	}
	_, err := w.Write(util.EscapeHTML(link.Label(source)))
	return ast.WalkSkipChildren, err
}

// renderInnerText drops the anchor or img wrapper and renders only the
// children, so link and image syntax leaves just its visible text.
func renderInnerText(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	return ast.WalkContinue, nil
}

// rulesHTML converts house-rules source text to safe HTML for display. The
// result only ever contains the element subset rulesMarkdown can emit, so it
// is safe to mark as pre-escaped template output.
func rulesHTML(source string) template.HTML {
	if strings.TrimSpace(source) == "" {
		return ""
	}
	var sb bytes.Buffer
	// Convert only reports writer errors, and a bytes.Buffer cannot fail.
	_ = rulesMarkdown.Convert(flattenIndent(source), &sb)
	return template.HTML(sb.String())
}

// flattenIndent caps each line's leading whitespace at three spaces. Four
// spaces or a tab would open an indented code block, which would silently
// restyle plain-text rules that use indentation for visual grouping; three
// spaces still nests list items.
func flattenIndent(source string) []byte {
	lines := strings.Split(source, "\n")
	for i, line := range lines {
		end := 0
		for end < len(line) && (line[end] == ' ' || line[end] == '\t') {
			end++
		}
		if width := strings.Count(line[:end], " ") + 4*strings.Count(line[:end], "\t"); width > 3 {
			lines[i] = "   " + line[end:]
		}
	}
	return []byte(strings.Join(lines, "\n"))
}
