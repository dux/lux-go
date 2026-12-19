package lux

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// catalog is every action sorted by group, then name.
func (a *App) catalog() []*action {
	out := make([]*action, 0, len(a.actions))
	for _, act := range a.actions {
		out = append(out, act)
	}
	sort.Slice(out, func(i, j int) bool {
		if gi, gj := out[i].group(), out[j].group(); gi != gj {
			return gi < gj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func apiBase(r *http.Request) string { return Scheme(r) + "://" + r.Host }

func (a *App) title() string {
	if u, err := url.Parse(a.Config.Host); err == nil && u.Hostname() != "" {
		return u.Hostname() + " API"
	}
	return "API"
}

// serveDocs is the API guide: HTML for browsers, markdown for everything else and ?format=md.
func (a *App) serveDocs(c *Ctx) error {
	if !a.Config.API.Docs {
		return NotFound("the API guide is off (api.docs: false)")
	}
	r, w := c.R, c.W
	guide := a.guide(apiBase(r))
	if r.URL.Query().Get("format") == "md" || !strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = w.Write([]byte(guide))
		return nil
	}
	var body bytes.Buffer
	if err := markdown.Convert([]byte(guide), &body); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page := strings.Replace(docsPage, "{{title}}", html.EscapeString(a.title()), 1)
	_, _ = w.Write([]byte(strings.Replace(page, "{{body}}", body.String(), 1)))
	return nil
}

func (a *App) guide(base string) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	cfg := a.Config
	line("# %s", a.title())
	line("")
	line("Base URL: `%s/api`. Raw markdown: [/api?format=md](/api?format=md). OpenAPI 3.1: [/api/openapi.json](/api/openapi.json).", base)
	line("")
	line("## Connect")
	line("")
	line("* Every action is `POST /api/<group>/<action>` with `Content-Type: application/json` and one JSON object of params as the body. No params means an empty body (no Content-Type needed) or `{}`.")
	line("* Unknown params are refused; `null` counts as absent, except for params typed `... or null` (nullable fields in `update`), where it clears the field.")
	if cfg.Auth.Path != "" {
		line("* Auth: the `%s` session cookie, set by signing in at `%s%s`. Actions marked `user` need it, `public` ones do not.", cfg.Auth.Cookie, base, cfg.Auth.Path)
	} else {
		line("* Auth: the `%s` session cookie. Actions marked `user` need it, `public` ones do not.", cfg.Auth.Cookie)
	}
	line("* With the session cookie, send the session's CSRF token (the page's `<meta name=\"csrf-token\">`) as `X-CSRF-Token`; requests with an `Authorization: Bearer` header need none, and the session cookie does not log them in.")
	if cfg.Dev() {
		line("* Development only, from localhost: `Authorization: Bearer <email or ref>` acts as that user.")
	}
	line("* Requests with an `Origin` header from another host are refused.")
	line("* Success: HTTP 200 `{\"ok\": true, \"data\": ...}`; `data` is null when the action returns nothing.")
	line("* Failure: `{\"ok\": false, \"error\": {\"code\": \"...\", \"message\": \"...\", \"fields\": {...}, \"id\": \"...\"}}` with the status of the code:")
	for _, c := range errorCodes {
		line("  * `%s` (%d) - %s", c.code, c.status, c.desc)
	}
	line("* Every object has a `ref`. Lists carry short exports; `show`, `create` and `update` return full ones. Related objects an item shows of its own come inline (`\"users\": [{...}]`); `include` holds the shorts of what the answer's objects name by ref, as `{model: {ref: short}}`.")
	line("* `list` actions return `{\"items\": [...], \"next\": \"...\"}`, newest first; pass `next` as `cursor` for the following page, until `next` is null.")
	line("* `update` takes the `updated_at` you last read: when the object changed since, it fails with `conflict` instead of overwriting the other change.")
	line("")
	line("## Example")
	line("")
	line("```sh")
	line("curl -s -X POST %s/api/auth/me -H 'Content-Type: application/json' -H 'X-CSRF-Token: ...' -b '%s=...'", base, cfg.Auth.Cookie)
	line("```")
	group := ""
	for _, act := range a.catalog() {
		if g := act.group(); g != group {
			group = g
			line("")
			line("## %s", group)
		}
		line("")
		line("### POST /api/%s", act.Name)
		line("")
		if act.Summary != "" {
			line("%s", act.Summary)
			line("")
		}
		auth := "user"
		if act.Public {
			auth = "public"
		}
		line("auth: %s", auth)
		line("")
		if len(act.params) == 0 {
			line("takes no params")
			continue
		}
		line("| param | type | required | description |")
		line("| --- | --- | --- | --- |")
		for _, p := range act.params {
			required := "no"
			if p.Required {
				required = "yes"
			}
			kind := p.Type
			if p.Nullable {
				kind += " or null"
			}
			line("| %s | %s | %s | %s |", p.Name, kind, required, strings.ReplaceAll(p.Desc, "|", "\\|"))
		}
	}
	return b.String()
}

type object = map[string]any

func (a *App) serveOpenAPI(c *Ctx) error {
	if !a.Config.API.Docs {
		return NotFound("the OpenAPI document is off (api.docs: false)")
	}
	body, err := json.MarshalIndent(a.openAPI(apiBase(c.R)), "", "  ")
	if err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = c.W.Write(body)
	return nil
}

func (a *App) openAPI(base string) object {
	paths := object{}
	var tags []object
	seen := map[string]bool{}
	failure := object{"application/json": object{"schema": object{"$ref": "#/components/schemas/Failure"}}}
	for _, act := range a.catalog() {
		group := act.group()
		if !seen[group] {
			seen[group] = true
			tags = append(tags, object{"name": group})
		}
		properties := object{}
		required := []string{}
		for _, p := range act.params {
			schema := object{"description": p.Desc}
			switch p.Type {
			case "string[]":
				schema["type"], schema["items"] = "array", object{"type": "string"}
			case "number[]":
				schema["type"], schema["items"] = "array", object{"type": "number"}
			case "date":
				schema["type"], schema["format"] = "string", "date"
			case "date[]":
				schema["type"], schema["items"] = "array", object{"type": "string", "format": "date"}
			case "object[]":
				schema["type"], schema["items"] = "array", object{"type": "object"}
			case "json":
				// any JSON value: no "type" keyword
			default:
				schema["type"] = p.Type
			}
			properties[p.Name] = schema
			if p.Nullable {
				schema["type"] = []any{schema["type"], "null"}
			}
			if p.Required {
				required = append(required, p.Name)
			}
		}
		body := object{"type": "object", "properties": properties, "additionalProperties": false}
		if len(required) > 0 {
			body["required"] = required
		}
		op := object{
			"operationId": operationID(act.Name),
			"tags":        []string{group},
			"summary":     act.Summary,
			"requestBody": object{"required": len(required) > 0, "content": object{"application/json": object{"schema": body}}},
			"responses": object{
				"200": object{"description": "the action ran", "content": object{"application/json": object{"schema": object{"$ref": "#/components/schemas/Success"}}}},
				"400": object{"description": "invalid_request", "content": failure},
				"401": object{"description": "unauthorized", "content": failure},
				"403": object{"description": "forbidden", "content": failure},
				"404": object{"description": "not_found or unknown_action", "content": failure},
				"409": object{"description": "conflict", "content": failure},
				"500": object{"description": "internal", "content": failure},
			},
		}
		if !act.Public {
			op["security"] = []object{{"session": []string{}}}
		}
		paths["/api/"+act.Name] = object{"post": op}
	}
	codes := make([]string, len(errorCodes))
	for i, c := range errorCodes {
		codes[i] = c.code
	}
	return object{
		"openapi": "3.1.0",
		"info":    object{"title": a.title(), "version": "1", "description": "POST-only JSON API. The guide is GET /api."},
		"servers": []object{{"url": base}},
		"tags":    tags,
		"paths":   paths,
		"components": object{
			"securitySchemes": object{"session": object{"type": "apiKey", "in": "cookie", "name": a.Config.Auth.Cookie}},
			"schemas": object{
				"Success": object{
					"type":       "object",
					"required":   []string{"ok", "data"},
					"properties": object{"ok": object{"const": true}, "data": object{"description": "the action's result; null when it returns nothing"}},
				},
				"Failure": object{
					"type":     "object",
					"required": []string{"ok", "error"},
					"properties": object{
						"ok": object{"const": false},
						"error": object{
							"type":     "object",
							"required": []string{"code", "message"},
							"properties": object{
								"code":    object{"type": "string", "enum": codes},
								"message": object{"type": "string"},
								"fields":  object{"type": "object", "additionalProperties": object{"type": "string"}},
								"id":      object{"type": "string", "description": "500s only: names the error in the server log"},
							},
						},
					},
				},
			},
		},
	}
}

// operationID camel-cases an action name: project/create -> projectCreate.
func operationID(name string) string {
	parts := strings.FieldsFunc(name, func(r rune) bool { return r == '/' || r == '_' })
	for i := 1; i < len(parts); i++ {
		parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
	}
	return strings.Join(parts, "")
}

const docsPage = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>{{title}}</title>
<style>
:root { --fg: #1f2328; --muted: #59636e; --bg: #ffffff; --border: #d1d9e0; --code: #f6f8fa; --link: #0969da; }
@media (prefers-color-scheme: dark) {
  :root { --fg: #e6edf3; --muted: #9198a1; --bg: #0d1117; --border: #3d444d; --code: #151b23; --link: #4493f8; }
}
* { box-sizing: border-box; }
body { margin: 0; background: var(--bg); color: var(--fg); font: 15px/1.6 -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif; }
main { max-width: 920px; margin: 0 auto; padding: 32px 24px 64px; }
h1 { font-size: 28px; margin: 0 0 16px; }
h2 { font-size: 21px; margin: 40px 0 12px; padding-bottom: 6px; border-bottom: 1px solid var(--border); }
h3 { font-size: 16px; margin: 28px 0 8px; font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
p, ul { margin: 8px 0; }
li { margin: 2px 0; }
a { color: var(--link); text-decoration: none; }
a:hover { text-decoration: underline; }
code { font: 13px/1.5 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; background: var(--code); border-radius: 4px; padding: 1px 5px; }
pre { background: var(--code); border: 1px solid var(--border); border-radius: 6px; padding: 12px 14px; overflow-x: auto; }
pre code { background: none; padding: 0; }
table { border-collapse: collapse; table-layout: fixed; width: 100%; margin: 8px 0 4px; font-size: 14px; }
th, td { border: 1px solid var(--border); padding: 6px 10px; text-align: left; vertical-align: baseline; }
th { background: var(--code); font-weight: 600; }
th:nth-child(1) { width: 26%; } th:nth-child(2) { width: 12%; } th:nth-child(3) { width: 12%; }
td { overflow-wrap: anywhere; }
td:first-child { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 13px; }
</style>
</head>
<body>
<main>
{{body}}
</main>
</body>
</html>
`
