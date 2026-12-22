package web

import (
	"strings"
	"testing"
)

func TestRulesHTML(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain paragraph",
			in:   "Check-in is 3pm.",
			want: "<p>Check-in is 3pm.</p>\n",
		},
		{
			name: "single newline stays visible",
			in:   "Check-in is 3pm.\nQuiet hours after 10pm.",
			want: "<p>Check-in is 3pm.<br>\nQuiet hours after 10pm.</p>\n",
		},
		{
			name: "blank line splits paragraphs",
			in:   "No fires after dark.\n\nPark in the driveway only.",
			want: "<p>No fires after dark.</p>\n<p>Park in the driveway only.</p>\n",
		},
		{
			name: "indented plain text stays prose",
			in:   "No fires after dark.\n\n    No pets in the cabin",
			want: "<p>No fires after dark.</p>\n<p>No pets in the cabin</p>\n",
		},
		{
			name: "tab-indented plain text stays prose",
			in:   "\tStart the fire before dark",
			want: "<p>Start the fire before dark</p>\n",
		},
		{
			name: "headings",
			in:   "# House Rules\n\n## Check-in",
			want: "<h1>House Rules</h1>\n<h2>Check-in</h2>\n",
		},
		{
			name: "bold and italic",
			in:   "**quiet** after *10pm*",
			want: "<p><strong>quiet</strong> after <em>10pm</em></p>\n",
		},
		{
			name: "bulleted list",
			in:   "- Bring kindling\n- No parties",
			want: "<ul>\n<li>Bring kindling</li>\n<li>No parties</li>\n</ul>\n",
		},
		{
			name: "numbered list",
			in:   "1. Wipe the table\n2. Start the fire",
			want: "<ol>\n<li>Wipe the table</li>\n<li>Start the fire</li>\n</ol>\n",
		},
		{
			name: "two-digit list keeps continuation paragraphs nested",
			in:   "9. Nine rules\n\n10. Ten rules\n\n    Second paragraph of item ten",
			want: "<ol start=\"9\">\n<li>\n<p>Nine rules</p>\n</li>\n<li>\n<p>Ten rules</p>\n" +
				"<p>Second paragraph of item ten</p>\n</li>\n</ol>\n",
		},
		{
			name: "empty input renders nothing",
			in:   "",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(rulesHTML(tc.in)); got != tc.want {
				t.Errorf("rulesHTML(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// House rules are admin-authored but guest-visible, so markup that could
// carry script or navigation must never reach the browser as live HTML.
func TestRulesHTMLNeutralizesUnsafeMarkup(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		contains string
		excludes []string
	}{
		{
			name:     "block raw html is escaped literal text",
			in:       "<script>alert(1)</script>",
			contains: "&lt;script&gt;alert(1)&lt;/script&gt;",
			excludes: []string{"<script>", "raw HTML omitted"},
		},
		{
			name:     "inline raw html is escaped literal text",
			in:       "text <b>bold</b> tail",
			contains: "<p>text &lt;b&gt;bold&lt;/b&gt; tail</p>",
			excludes: []string{"<b>", "raw HTML omitted"},
		},
		{
			name:     "links render as their text, not anchors",
			in:       "[click](javascript:alert(1))",
			contains: "<p>click</p>",
			excludes: []string{"<a ", "href", "javascript:"},
		},
		{
			name:     "images render as their alt text, not img tags",
			in:       "![dog](http://evil.example/x.png)",
			contains: "<p>dog</p>",
			excludes: []string{"<img", "src", "evil.example"},
		},
		{
			name:     "autolinks render as plain urls",
			in:       "<https://evil.example/steal>",
			contains: "<p>https://evil.example/steal</p>",
			excludes: []string{"<a ", "href"},
		},
		{
			name:     "reference definitions never become anchors",
			in:       "[click]: javascript:alert(1)\n\n[click]",
			contains: "<p>click</p>",
			excludes: []string{"<a ", "href", "javascript:"},
		},
		{
			name:     "nested link targets are dropped with the wrapper",
			in:       "[![alt](http://evil.example/x.png)](javascript:alert(1))",
			contains: "<p>alt</p>",
			excludes: []string{"<a ", "<img", "href", "javascript:", "evil.example"},
		},
		{
			name:     "fenced code becomes escaped literal text",
			in:       "```\n<script>alert(1)</script>\n```",
			contains: "&lt;script&gt;alert(1)&lt;/script&gt;",
			excludes: []string{"<pre>", "<code>", "<script>"},
		},
		{
			name:     "multi-line html block keeps its closure as escaped text",
			in:       "<div>\nalert(1)\n</div>",
			contains: "&lt;div&gt;<br>\nalert(1)<br>\n&lt;/div&gt;",
			excludes: []string{"<div>", "</div>"},
		},
		{
			// Escaped block bodies bypass goldmark's hard-wrap renderer, so
			// their source newlines must become <br> or the browser collapses
			// them and multi-line blocks render flattened onto one line.
			name:     "multi-line indented code keeps its line breaks",
			in:       "    First indented line\n    Second indented line",
			contains: "<p>First indented line<br>\nSecond indented line</p>",
			excludes: []string{"<pre>", "<code>"},
		},
		{
			// A CommonMark type 1 block ends on its closing tag line, which
			// goldmark stores in ClosureLine rather than Lines().
			name:     "html block closing line is escaped",
			in:       "<pre>\n<b>quiet after 10pm</b>\n</pre>",
			contains: "&lt;/pre&gt;",
			excludes: []string{"<pre>", "</pre>", "<b>"},
		},
		{
			name:     "blockquote loses its wrapper and keeps its text",
			in:       "> No shoes inside\n> After 10pm",
			contains: "<p>No shoes inside<br>\nAfter 10pm</p>",
			excludes: []string{"<blockquote>"},
		},
		{
			name:     "thematic breaks are dropped",
			in:       "No fires\n\n---\n\nQuiet hours",
			contains: "<p>No fires</p>",
			excludes: []string{"<hr>"},
		},
		{
			name:     "inline code collapses to plain text",
			in:       "Check the `wifi` password",
			contains: "<p>Check the wifi password</p>",
			excludes: []string{"<code>"},
		},
		{
			name:     "indented code inside a blockquote is escaped literal text",
			in:       ">     quiet after 10pm",
			contains: "quiet after 10pm",
			excludes: []string{"<pre>", "<code>", "<blockquote>"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := string(rulesHTML(tc.in))
			if !strings.Contains(got, tc.contains) {
				t.Errorf("rulesHTML(%q) = %q, want it to contain %q", tc.in, got, tc.contains)
			}
			for _, ex := range tc.excludes {
				if strings.Contains(got, ex) {
					t.Errorf("rulesHTML(%q) = %q, want it to exclude %q", tc.in, got, ex)
				}
			}
		})
	}
}
