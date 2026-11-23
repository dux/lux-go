package lux

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// hamlVoid elements never get a close tag.
var hamlVoid = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true,
	"input": true, "link": true, "meta": true, "source": true, "track": true, "wbr": true,
}

// hamlBlock is an open element or control line waiting for its closer.
type hamlBlock struct {
	indent  int
	closer  string
	control bool
}

// compileHAML turns a small HAML subset into html/template source: elements with .class, #id,
// {ruby: "attrs"} or (html="attrs") (may span lines), "= expr", "- if/else if/else/with/range",
// "-#" comments, ":javascript", ":css", ":plain" and ":preserve" filters, "!!!" and "\" escapes.
// Every other line is copied as template text.
// Lines are joined with no whitespace; a line right after text (not a tag, a control line or a
// closing tag) gets one space, so "Hello" and "world" on two lines stay two words.
func compileHAML(src string) (string, error) {
	var b strings.Builder
	var stack []hamlBlock
	prevIndent, opened, prevVoid, comment := 0, false, "", -1
	textBefore := false // the last visible line ended in text, with no control line since
	closeTo := func(indent int, inclusive bool) {
		for len(stack) > 0 {
			top := stack[len(stack)-1]
			if top.indent < indent || (top.indent == indent && !inclusive) {
				return
			}
			b.WriteString(top.closer)
			stack = stack[:len(stack)-1]
		}
	}

	lines := strings.Split(src, "\n")
	for i := 0; i < len(lines); i++ {
		n := i + 1
		fail := func(format string, args ...any) (string, error) {
			return "", fmt.Errorf("line %d: %s", n, fmt.Sprintf(format, args...))
		}
		line := strings.TrimSuffix(lines[i], "\r")
		body := strings.TrimLeft(line, " \t")
		if strings.TrimSpace(body) == "" {
			continue
		}
		ws := line[:len(line)-len(body)]
		if strings.Contains(ws, "\t") {
			return fail("indent with spaces")
		}
		indent := len(ws)
		if comment >= 0 {
			if indent > comment {
				continue
			}
			comment = -1
		}
		if indent > prevIndent {
			if prevVoid != "" {
				return fail("void element %s cannot have content", prevVoid)
			}
			if !opened {
				return fail("unexpected indentation")
			}
		}
		prevIndent, opened, prevVoid = indent, false, ""

		if rest := strings.TrimSpace(strings.TrimPrefix(body, "- ")); strings.HasPrefix(body, "- ") && (rest == "else" || strings.HasPrefix(rest, "else ")) {
			closeTo(indent, false)
			if len(stack) == 0 || !stack[len(stack)-1].control || stack[len(stack)-1].indent != indent {
				return fail("else without if")
			}
			switch cond := strings.TrimSpace(strings.TrimPrefix(rest, "else")); {
			case cond == "":
				b.WriteString("{{else}}")
			case strings.HasPrefix(cond, "if "):
				b.WriteString("{{else " + cond + "}}")
			default:
				return fail("unknown control %q", "else "+strings.Fields(cond)[0])
			}
			opened, textBefore = true, false
			continue
		}
		if strings.HasPrefix(body, "-#") {
			closeTo(indent, true)
			comment = indent
			continue
		}
		if strings.HasPrefix(body, "- $") {
			// a template variable: lives until the end of the block it is in, like {{$x := ...}}
			closeTo(indent, true)
			b.WriteString("{{" + strings.TrimSpace(body[2:]) + "}}")
			textBefore = false
			continue
		}
		if strings.HasPrefix(body, "- ") {
			closeTo(indent, true)
			word, expr, _ := strings.Cut(strings.TrimSpace(body[2:]), " ")
			if word != "if" && word != "with" && word != "range" {
				return fail("unknown control %q", word)
			}
			if expr = strings.TrimSpace(expr); expr == "" {
				return fail("- %s needs an expression", word)
			}
			b.WriteString("{{" + word + " " + expr + "}}")
			stack = append(stack, hamlBlock{indent: indent, closer: "{{end}}", control: true})
			opened, textBefore = true, false
			continue
		}

		before := b.Len()
		closeTo(indent, true)
		if textBefore && b.Len() == before {
			b.WriteByte(' ')
		}
		var out string
		switch {
		case strings.HasPrefix(body, "!!!"):
			out = "<!doctype html>"
		case body[0] == '=':
			out = "{{" + strings.TrimSpace(body[1:]) + "}}"
		case hamlFilter.MatchString(body):
			var content []string
			content, i = hamlFilterBody(lines, i+1, indent)
			switch name := strings.TrimSpace(body[1:]); name {
			case "javascript":
				// the request's CSP nonce, so a policy without 'unsafe-inline' runs it
				out = "<script nonce=\"{{cspNonce $}}\">\n" + strings.Join(content, "\n") + "\n</script>"
			case "css":
				out = "<style>\n" + strings.Join(content, "\n") + "\n</style>"
			case "plain", "preserve":
				out = strings.Join(content, "\n")
			default:
				return fail("unknown filter :%s", name)
			}
		case body[0] == '%' || body[0] == '.' || body[0] == '#':
			el, err := parseHAMLElement(body)
			// an attribute list left open continues on the next lines
			for errors.Is(err, errHAMLOpen) && i+1 < len(lines) {
				i++
				body += " " + strings.TrimSpace(lines[i])
				el, err = parseHAMLElement(body)
			}
			if err != nil {
				return fail("%s", err.Error())
			}
			switch {
			case el.void && el.content != "":
				return fail("void element %s cannot have content", el.name)
			case el.void:
				out = el.open
				prevVoid = el.name
			case el.content != "":
				out = el.open + el.content + "</" + el.name + ">"
			default:
				out = el.open
				stack = append(stack, hamlBlock{indent: indent, closer: "</" + el.name + ">"})
				opened = true
			}
		case body[0] == '\\':
			out = body[1:]
		default:
			out = strings.TrimRight(body, " ")
		}
		b.WriteString(out)
		textBefore = !strings.HasSuffix(out, ">")
	}
	closeTo(0, true)
	return b.String(), nil
}

// hamlFilter is a filter line such as ":javascript".
var hamlFilter = regexp.MustCompile(`^:[a-z]+\s*$`)

// hamlFilterBody collects the lines from start that are blank or indented deeper than indent,
// dedented by the shallowest of them and with trailing blank lines dropped. It returns them and
// the index of the last line consumed.
func hamlFilterBody(lines []string, start, indent int) ([]string, int) {
	end, cut := start, -1
	for ; end < len(lines); end++ {
		line := strings.TrimRight(lines[end], " \t\r")
		if line == "" {
			continue
		}
		ws := len(line) - len(strings.TrimLeft(line, " \t"))
		if ws <= indent {
			break
		}
		if cut < 0 || ws < cut {
			cut = ws
		}
	}
	var out []string
	for _, line := range lines[start:end] {
		if line = strings.TrimRight(line, " \t\r"); line != "" {
			line = line[cut:]
		}
		out = append(out, line)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out, end - 1
}

// hamlElement is one parsed element line; content is "" when the element opens a block.
type hamlElement struct {
	name, open, content string
	void                bool
}

type hamlAttr struct {
	name, value string
	boolean     bool
}

func parseHAMLElement(s string) (hamlElement, error) {
	el := hamlElement{name: "div"}
	p := 0
	if s[0] == '%' {
		el.name, p = hamlName(s, 1, true)
		if el.name == "" {
			return el, errors.New("bad tag name")
		}
	}
	var id string
	var classes []string
	for p < len(s) && (s[p] == '.' || s[p] == '#') {
		kind := s[p]
		var v string
		v, p = hamlName(s, p+1, true)
		if v == "" {
			return el, errors.New("bad class or id")
		}
		if kind == '.' {
			classes = append(classes, v)
		} else {
			id = v
		}
	}

	var attrs []hamlAttr
	var err error
	if p < len(s) && s[p] == '{' {
		attrs, p, err = parseRubyAttrs(s, p+1)
	} else if p < len(s) && s[p] == '(' {
		attrs, p, err = parseHTMLAttrs(s, p+1)
	}
	if err != nil {
		return el, err
	}
	if p < len(s) && s[p] == '/' {
		el.void = true
		p++
	}
	el.void = el.void || hamlVoid[el.name]

	switch rest := s[p:]; {
	case rest == "" || strings.TrimSpace(rest) == "":
	case rest[0] == '=':
		el.content = "{{" + strings.TrimSpace(rest[1:]) + "}}"
	case rest[0] == ' ':
		el.content = strings.TrimSpace(rest)
	default:
		return el, fmt.Errorf("bad element syntax near %q", rest)
	}

	var other []string
	for _, a := range attrs {
		switch {
		case a.name == "id":
			id = a.value
		case a.name == "class":
			if a.value != "" {
				classes = append(classes, a.value)
			}
		case a.boolean:
			other = append(other, " "+a.name)
		default:
			other = append(other, " "+a.name+`="`+a.value+`"`)
		}
	}
	var b strings.Builder
	b.WriteString("<" + el.name)
	if id != "" {
		b.WriteString(` id="` + id + `"`)
	}
	if len(classes) > 0 {
		b.WriteString(` class="` + strings.Join(classes, " ") + `"`)
	}
	b.WriteString(strings.Join(other, ""))
	b.WriteString(">")
	el.open = b.String()
	return el, nil
}

// hamlName reads [A-Za-z0-9_-]+ from s at p, plus ':' for tag, attribute, class and id names
// (Tailwind variants such as .hover:underline).
func hamlName(s string, p int, colon bool) (string, int) {
	start := p
	for p < len(s) {
		c := s[p]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || colon && c == ':' {
			p++
			continue
		}
		break
	}
	return s[start:p], p
}

var (
	errHAMLAttr = errors.New("bad attribute syntax")
	errHAMLOpen = errors.New("unclosed attribute list")
)

func skipSpace(s string, p int) int {
	for p < len(s) && (s[p] == ' ' || s[p] == '\t') {
		p++
	}
	return p
}

// parseRubyAttrs reads `key: "value", 'data-x': true, size: 18, hidden: false}` from s at p,
// past the '{'. false drops the attribute. errHAMLOpen means s ended before the '}'.
func parseRubyAttrs(s string, p int) ([]hamlAttr, int, error) {
	var attrs []hamlAttr
	for {
		if p = skipSpace(s, p); p >= len(s) {
			return nil, p, errHAMLOpen
		}
		if s[p] == '}' {
			return attrs, p + 1, nil
		}
		var key string
		var ok bool
		if s[p] == '"' || s[p] == '\'' {
			key, p, ok = hamlQuoted(s, p+1, s[p])
		} else {
			key, p = hamlName(s, p, false)
			ok = key != ""
		}
		if !ok || p >= len(s) || s[p] != ':' {
			return nil, p, errHAMLAttr
		}
		if p = skipSpace(s, p+1); p >= len(s) {
			return nil, p, errHAMLOpen
		}
		switch {
		case s[p] == '"' || s[p] == '\'':
			var v string
			if v, p, ok = hamlQuoted(s, p+1, s[p]); !ok {
				return nil, p, errHAMLAttr
			}
			attrs = append(attrs, hamlAttr{name: key, value: v})
		case s[p] == '-' || s[p] >= '0' && s[p] <= '9':
			start := p
			for p++; p < len(s) && (s[p] == '.' || s[p] >= '0' && s[p] <= '9'); p++ {
			}
			attrs = append(attrs, hamlAttr{name: key, value: s[start:p]})
		case strings.HasPrefix(s[p:], "true"):
			attrs = append(attrs, hamlAttr{name: key, boolean: true})
			p += 4
		case strings.HasPrefix(s[p:], "false"):
			p += 5
		default:
			return nil, p, errHAMLAttr
		}
		switch p = skipSpace(s, p); {
		case p >= len(s):
			return nil, p, errHAMLOpen
		case s[p] == ',':
			p++
		case s[p] == '}':
		default:
			return nil, p, errHAMLAttr
		}
	}
}

// parseHTMLAttrs reads `href="/x" alt='y' disabled)` from s at p, past the '('. errHAMLOpen
// means s ended before the ')'.
func parseHTMLAttrs(s string, p int) ([]hamlAttr, int, error) {
	var attrs []hamlAttr
	for {
		if p = skipSpace(s, p); p >= len(s) {
			return nil, p, errHAMLOpen
		}
		if s[p] == ')' {
			return attrs, p + 1, nil
		}
		var name string
		if name, p = hamlName(s, p, true); name == "" {
			return nil, p, errHAMLAttr
		}
		a := hamlAttr{name: name, boolean: true}
		if p < len(s) && s[p] == '=' {
			var ok bool
			if p+1 >= len(s) || s[p+1] != '"' && s[p+1] != '\'' {
				return nil, p, errHAMLAttr
			}
			if a.value, p, ok = hamlQuoted(s, p+2, s[p+1]); !ok {
				return nil, p, errHAMLAttr
			}
			a.boolean = false
		}
		if p < len(s) && s[p] != ' ' && s[p] != '\t' && s[p] != ')' {
			return nil, p, errHAMLAttr
		}
		attrs = append(attrs, a)
	}
}

// hamlQuoted reads a string quoted with q (' or ") from s at p, past the opening quote, for a
// double-quoted attribute: \" and " become &quot;, \' a quote and \\ a backslash; inside {{ }}
// everything is copied as is, quotes included.
func hamlQuoted(s string, p int, q byte) (string, int, bool) {
	var b strings.Builder
	depth := 0
	for p < len(s) {
		switch c := s[p]; {
		case strings.HasPrefix(s[p:], "{{"):
			depth++
			b.WriteString("{{")
			p += 2
		case depth > 0 && strings.HasPrefix(s[p:], "}}"):
			depth--
			b.WriteString("}}")
			p += 2
		case depth > 0:
			b.WriteByte(c)
			p++
		case c == q:
			return b.String(), p + 1, true
		case c == '\\' && p+1 < len(s) && (s[p+1] == '"' || s[p+1] == '\'' || s[p+1] == '\\'):
			if s[p+1] == '"' {
				b.WriteString("&quot;")
			} else {
				b.WriteByte(s[p+1])
			}
			p += 2
		case c == '"':
			b.WriteString("&quot;")
			p++
		default:
			b.WriteByte(c)
			p++
		}
	}
	return "", p, false
}
