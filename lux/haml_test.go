package lux

import (
	"strings"
	"testing"
)

func TestCompileHAML(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"doctype", "!!!", "<!doctype html>"},
		{"inline text", "%p hi", "<p>hi</p>"},
		{"inline expr", "%h1= .Var.title", "<h1>{{.Var.title}}</h1>"},
		{"expr line", "= .Var.title", "{{.Var.title}}"},
		{"crlf", "%p a\r\n%p b\r\n", "<p>a</p><p>b</p>"},
		{
			"shortcuts and ruby attrs",
			".a.b#x{class: \"c\", \"data-id\": \"{{.Ref}}\", hidden: true, open: false}\n  %span x",
			"<div id=\"x\" class=\"a b c\" data-id=\"{{.Ref}}\" hidden><span>x</span></div>",
		},
		{"id attr replaces shortcut", "%p#a{id: \"b\"} x", "<p id=\"b\">x</p>"},
		{"html attrs", "%a(href=\"/x\" disabled) go", "<a href=\"/x\" disabled>go</a>"},
		{"void and self-closing", "%br\n%img{src: \"/a.png\"}/", "<br><img src=\"/a.png\">"},
		{
			"nesting closes in order",
			"%ul\n  %li\n    %b a\n\n  %li b\n%p c",
			"<ul><li><b>a</b></li><li>b</li></ul><p>c</p>",
		},
		{
			"if, else if, else",
			"- if .A\n  a\n- else if .B\n  %b b\n- else\n  c",
			"{{if .A}}a{{else if .B}}<b>b</b>{{else}}c{{end}}",
		},
		{
			"with, else inside an element",
			"%div\n  - with .U\n    = .Name\n  - else\n    guest\n%p x",
			"<div>{{with .U}}{{.Name}}{{else}}guest{{end}}</div><p>x</p>",
		},
		{"range", "- range $i, $t := .Var.items\n  %li= $t", "{{range $i, $t := .Var.items}}<li>{{$t}}</li>{{end}}"},
		{
			"variable lines, also inside a block",
			"- $o := .Var.org\n%p= $o\n- with .U\n  - $n := .Name\n  %b= $n\n%i x",
			"{{$o := .Var.org}}<p>{{$o}}</p>{{with .U}}{{$n := .Name}}<b>{{$n}}</b>{{end}}<i>x</i>",
		},
		{"comment skips nested lines", "-# note\n  %p hidden\n    deeper\n%p shown", "<p>shown</p>"},
		{
			"no whitespace after a tag, one space after text",
			"%p\n  Hello  \n  world\n  %a(href=\"/\") sign in\n  now\n  %b\n    bold\n  done",
			"<p>Hello world <a href=\"/\">sign in</a>now <b>bold</b>done</p>",
		},
		{"escape", "\\- not control", "- not control"},
		{"raw text", "<b>{{.X}}</b> :plain", "<b>{{.X}}</b> :plain"},
		{
			"quotes inside actions and escapes",
			"%a{title: \"{{printf \"%s\" .X}}\", alt: \"say \\\"hi\\\" \\\\o/\"} x",
			"<a title=\"{{printf \"%s\" .X}}\" alt=\"say &quot;hi&quot; \\o/\">x</a>",
		},
		{
			"javascript filter keeps lines, blank ones too",
			"%div\n  :javascript\n    var a = {{.A}};\n\n    if (a) {\n      go()\n    }\n\n%p x",
			"<div><script nonce=\"{{cspNonce $}}\">\nvar a = {{.A}};\n\nif (a) {\n  go()\n}\n</script></div><p>x</p>",
		},
		{"css filter", ":css\n  .a { color: red }\n%p x", "<style>\n.a { color: red }\n</style><p>x</p>"},
		{
			"plain filter is text",
			"%p\n  :plain\n    %b {{.X}}\n      - deeper\n  after",
			"<p>%b {{.X}}\n  - deeper after</p>",
		},
		{"preserve filter", "%pre\n  :preserve\n    GET /a\n\n    GET /b", "<pre>GET /a\n\nGET /b</pre>"},
		{
			"multi-line ruby attrs",
			"%a{href: \"/x\",\n   class: \"y\",\n   hidden: true} go\n%p z",
			"<a class=\"y\" href=\"/x\" hidden>go</a><p>z</p>",
		},
		{"multi-line html attrs", "%a(href=\"/x\"\n  disabled)\n  go", "<a href=\"/x\" disabled>go</a>"},
		{
			"single quotes",
			"%a{href: '/x', 'data-x': 'say \"hi\"', title: 'it\\'s'} go",
			"<a href=\"/x\" data-x=\"say &quot;hi&quot;\" title=\"it's\">go</a>",
		},
		{"html attrs single quotes", "%a(href='/x' title='\"') go", "<a href=\"/x\" title=\"&quot;\">go</a>"},
		{"number value", "%ui-icon{size: 14, x: -1.5} gear", "<ui-icon size=\"14\" x=\"-1.5\">gear</ui-icon>"},
		{"tailwind variant classes", "%span.hidden.d:inline.hover:underline= .Name", "<span class=\"hidden d:inline hover:underline\">{{.Name}}</span>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := compileHAML(tc.src)
			if err != nil || got != tc.want {
				t.Errorf("compileHAML(%q)\n got %q, %v\nwant %q", tc.src, got, err, tc.want)
			}
		})
	}
}

func TestCompileHAMLErrors(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"tab indent", "%p\n\t%b x", "line 2: indent with spaces"},
		{"indent under inline content", "%p x\n  %b y", "line 2: unexpected indentation"},
		{"indent under text", "hello\n  world", "line 2: unexpected indentation"},
		{"else without if", "%p\n- else", "line 2: else without if"},
		{"else at the wrong depth", "- if .A\n  %p a\n  - else", "line 3: else without if"},
		{"unknown control", "- each .X", `line 1: unknown control "each"`},
		{"indent under a variable", "- $x := .A\n  %p y", "line 2: unexpected indentation"},
		{"void with inline content", "%br x", "line 1: void element br cannot have content"},
		{"void with nested lines", "%img/\n  x", "line 2: void element img cannot have content"},
		{"unquoted ruby value", "%a{href: /x} go", "line 1: bad attribute syntax"},
		{"unterminated string", "%a{href: \"/x} go", "line 1: bad attribute syntax"},
		{"html value without quotes", "%a(href=/x) go", "line 1: bad attribute syntax"},
		{"unknown filter", "%p\n  :ruby\n    x = 1", "line 2: unknown filter :ruby"},
		{"attrs never closed", "%a{href: \"/x\",\n  class: \"y\"", "line 1: unclosed attribute list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := compileHAML(tc.src)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("compileHAML(%q) = %q, %v; want error %q", tc.src, got, err, tc.want)
			}
		})
	}
}
