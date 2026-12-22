package web

import (
	"bytes"
	"html/template"
	"io"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// rulesMarkdown renders house-rules source as the documented subset: headings,
// bold, italic, ordered and unordered lists, and paragraph breaks. Anything
// outside that subset is neutralized rather than rendered live: raw HTML,
// fenced code, and indented code become escaped literal paragraphs, links,
// images, autolinks, and inline code collapse to their visible text,
// blockquotes lose their wrapper, and thematic breaks are dropped. Admin
// rules can therefore never inject live markup into guest pages, and the
// rendered surface cannot silently grow past what the admin hint advertises.
// Single newlines become <br> so plain-text rules keep the line breaks their
// author typed.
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
	reg.Register(ast.KindFencedCodeBlock, renderEscapedSource)
	reg.Register(ast.KindCodeBlock, renderEscapedSource)
	reg.Register(ast.KindAutoLink, renderEscapedLabel)
	reg.Register(ast.KindLink, renderInnerText)
	reg.Register(ast.KindImage, renderInnerText)
	reg.Register(ast.KindCodeSpan, renderInnerText)
	reg.Register(ast.KindBlockquote, renderInnerText)
	reg.Register(ast.KindThematicBreak, renderNothing)
}

// renderEscapedSource writes the node's original source HTML-escaped, so typed
// HTML or code shows up as literal text the admin entered. Block-level nodes
// (HTMLBlock, FencedCodeBlock, indented CodeBlock) arrive wrapped in a
// paragraph whose source newlines become <br>, so escaped prose keeps the line
// breaks its author typed; inline RawHTML segments stay unwrapped. An HTML
// block's closing line lives in ClosureLine, not Lines(), so it is appended
// separately when present.
func renderEscapedSource(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	var body bytes.Buffer
	switch node := n.(type) {
	case *ast.RawHTML:
		for i := 0; i < node.Segments.Len(); i++ {
			seg := node.Segments.At(i)
			if _, err := w.Write(util.EscapeHTML(seg.Value(source))); err != nil {
				return ast.WalkSkipChildren, err
			}
		}
		return ast.WalkSkipChildren, nil
	case *ast.HTMLBlock:
		if err := writeEscapedLines(&body, node.Lines(), source); err != nil {
			return ast.WalkSkipChildren, err
		}
		if node.HasClosure() {
			body.Write(util.EscapeHTML(node.ClosureLine.Value(source)))
		}
	case interface{ Lines() *text.Segments }:
		if err := writeEscapedLines(&body, node.Lines(), source); err != nil {
			return ast.WalkSkipChildren, err
		}
	}
	if _, err := w.WriteString("<p>"); err != nil {
		return ast.WalkSkipChildren, err
	}
	// Escaped bodies bypass goldmark's hard-wrap renderer, so convert their
	// source newlines to <br> here; without this the browser collapses them
	// and multi-line blocks render flattened onto one line.
	escaped := bytes.ReplaceAll(bytes.TrimRight(body.Bytes(), "\n"), []byte("\n"), []byte("<br>\n"))
	if _, err := w.Write(escaped); err != nil {
		return ast.WalkSkipChildren, err
	}
	_, err := w.WriteString("</p>\n")
	if err != nil {
		return ast.WalkSkipChildren, err
	}
	return ast.WalkSkipChildren, nil
}

// writeEscapedLines writes each source segment of a block node HTML-escaped.
func writeEscapedLines(w io.Writer, segs *text.Segments, source []byte) error {
	for i := 0; i < segs.Len(); i++ {
		seg := segs.At(i)
		if _, err := w.Write(util.EscapeHTML(seg.Value(source))); err != nil {
			return err
		}
	}
	return nil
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

// renderInnerText drops the wrapper element and renders only the children, so
// link, image, inline-code, and blockquote syntax leaves just its visible text.
func renderInnerText(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	return ast.WalkContinue, nil
}

// renderNothing emits nothing for a node that has no representation in the
// documented subset, such as a thematic break.
func renderNothing(w util.BufWriter, source []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	return ast.WalkSkipChildren, nil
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
	_ = rulesMarkdown.Convert([]byte(source), &sb)
	return template.HTML(sb.String())
}
