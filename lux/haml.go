package lux

import (
	"errors"
	"fmt"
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
// {ruby: "attrs"} or (html="attrs"), "= expr", "- if/else if/else/with/range", "-#" comments,
// "!!!" and "\" escapes. Every other line is copied as template text.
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

	for i, line := range strings.Split(src, "\n") {
		n := i + 1
		fail := func(format string, args ...any) (string, error) {
			return "", fmt.Errorf("line %d: %s", n, fmt.Sprintf(format, args...))
		}
		line = strings.TrimSuffix(line, "\r")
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
		case body[0] == '%' || body[0] == '.' || body[0] == '#':
			el, err := parseHAMLElement(body)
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
		v, p = hamlName(s, p+1, false)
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

// hamlName reads [A-Za-z0-9_-]+ from s at p, plus ':' for tag and attribute names.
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

var errHAMLAttr = errors.New("bad attribute syntax")

func skipSpace(s string, p int) int {
	for p < len(s) && (s[p] == ' ' || s[p] == '\t') {
		p++
	}
	return p
}

// parseRubyAttrs reads `key: "value", "data-x": true, hidden: false}` from s at p, past the '{'.
// false drops the attribute.
func parseRubyAttrs(s string, p int) ([]hamlAttr, int, error) {
	var attrs []hamlAttr
	for {
		if p = skipSpace(s, p); p < len(s) && s[p] == '}' {
			return attrs, p + 1, nil
		}
		var key string
		var ok bool
		if p < len(s) && s[p] == '"' {
			key, p, ok = hamlQuoted(s, p+1)
		} else {
			key, p = hamlName(s, p, false)
			ok = key != ""
		}
		if !ok || p >= len(s) || s[p] != ':' {
			return nil, p, errHAMLAttr
		}
		p = skipSpace(s, p+1)
		switch {
		case p < len(s) && s[p] == '"':
			var v string
			if v, p, ok = hamlQuoted(s, p+1); !ok {
				return nil, p, errHAMLAttr
			}
			attrs = append(attrs, hamlAttr{name: key, value: v})
		case strings.HasPrefix(s[p:], "true"):
			attrs = append(attrs, hamlAttr{name: key, boolean: true})
			p += 4
		case strings.HasPrefix(s[p:], "false"):
			p += 5
		default:
			return nil, p, errHAMLAttr
		}
		switch p = skipSpace(s, p); {
		case p < len(s) && s[p] == ',':
			p++
		case p < len(s) && s[p] == '}':
		default:
			return nil, p, errHAMLAttr
		}
	}
}

// parseHTMLAttrs reads `href="/x" disabled)` from s at p, past the '('.
func parseHTMLAttrs(s string, p int) ([]hamlAttr, int, error) {
	var attrs []hamlAttr
	for {
		if p = skipSpace(s, p); p < len(s) && s[p] == ')' {
			return attrs, p + 1, nil
		}
		var name string
		if name, p = hamlName(s, p, true); name == "" {
			return nil, p, errHAMLAttr
		}
		a := hamlAttr{name: name, boolean: true}
		if p < len(s) && s[p] == '=' {
			var ok bool
			if p+1 >= len(s) || s[p+1] != '"' {
				return nil, p, errHAMLAttr
			}
			if a.value, p, ok = hamlQuoted(s, p+2); !ok {
				return nil, p, errHAMLAttr
			}
			a.boolean = false
		}
		if p >= len(s) || s[p] != ' ' && s[p] != '\t' && s[p] != ')' {
			return nil, p, errHAMLAttr
		}
		attrs = append(attrs, a)
	}
}

// hamlQuoted reads a double-quoted string from s at p, past the opening quote. \" becomes
// &quot; and \\ a backslash; inside {{ }} everything is copied as is, quotes included.
func hamlQuoted(s string, p int) (string, int, bool) {
	var b strings.Builder
	depth := 0
	for p < len(s) {
		switch {
		case strings.HasPrefix(s[p:], "{{"):
			depth++
			b.WriteString("{{")
			p += 2
		case depth > 0 && strings.HasPrefix(s[p:], "}}"):
			depth--
			b.WriteString("}}")
			p += 2
		case depth > 0:
			b.WriteByte(s[p])
			p++
		case s[p] == '\\' && p+1 < len(s) && s[p+1] == '"':
			b.WriteString("&quot;")
			p += 2
		case s[p] == '\\' && p+1 < len(s) && s[p+1] == '\\':
			b.WriteByte('\\')
			p += 2
		case s[p] == '"':
			return b.String(), p + 1, true
		default:
			b.WriteByte(s[p])
			p++
		}
	}
	return "", p, false
}
