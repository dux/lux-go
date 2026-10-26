package lux

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDocs(t *testing.T) {
	app := newApp(t, nil, nil)
	status, md := do(app, httptest.NewRequest(http.MethodGet, "/api?format=md", nil))
	for _, want := range []string{"# lvh.me API", "## project", "### POST /api/project/create", "| name | string | yes | project name |", "| description | string | no |", "### POST /api/auth/me", "auth: public", "`forbidden` (403)"} {
		if status != 200 || !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	if strings.Index(md, "## auth") > strings.Index(md, "## project") {
		t.Error("groups not sorted")
	}

	req := httptest.NewRequest(http.MethodGet, "/api/", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	if status, page := do(app, req); status != 200 || !strings.Contains(page, "<h3>POST /api/project/create</h3>") || !strings.Contains(page, "<table>") {
		t.Errorf("html = %d %s", status, page)
	}

	status, body := do(app, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	var doc struct {
		OpenAPI string `json:"openapi"`
		Paths   map[string]struct {
			Post struct {
				OperationID string `json:"operationId"`
				Security    []any  `json:"security"`
				RequestBody struct {
					Content map[string]struct {
						Schema struct {
							AdditionalProperties *bool    `json:"additionalProperties"`
							Required             []string `json:"required"`
						} `json:"schema"`
					} `json:"content"`
				} `json:"requestBody"`
			} `json:"post"`
		} `json:"paths"`
	}
	if err := json.Unmarshal([]byte(body), &doc); status != 200 || err != nil {
		t.Fatalf("openapi = %d %v", status, err)
	}
	create := doc.Paths["/api/project/create"].Post
	schema := create.RequestBody.Content["application/json"].Schema
	if doc.OpenAPI != "3.1.0" || create.OperationID != "projectCreate" || schema.AdditionalProperties == nil || *schema.AdditionalProperties ||
		strings.Join(schema.Required, ",") != "name,owner_ref" || len(create.Security) != 1 {
		t.Errorf("openapi project/create = %+v", create)
	}
	if me := doc.Paths["/api/auth/me"].Post; me.OperationID != "authMe" || me.Security != nil {
		t.Errorf("openapi auth/me = %+v", me)
	}

	app.Config.API.Docs = false
	for _, path := range []string{"/api", "/api/openapi.json"} {
		if status, _ := do(app, httptest.NewRequest(http.MethodGet, path, nil)); status != 404 {
			t.Errorf("%s with docs off = %d", path, status)
		}
	}
}
