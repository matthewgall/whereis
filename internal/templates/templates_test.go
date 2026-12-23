package templates

import (
	"bytes"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	tmpl, err := Load()
	if err != nil {
		t.Fatalf("load templates: %v", err)
	}
	for _, name := range []string{"index.html", "login.html", "admin.html"} {
		if _, ok := tmpl.sets[name]; !ok {
			t.Fatalf("missing template %s", name)
		}
	}
}

func TestLayoutRender(t *testing.T) {
	tmpl, err := Load()
	if err != nil {
		t.Fatalf("load templates: %v", err)
	}

	cases := []struct {
		name     string
		data     map[string]any
		contains string
	}{
		{"index.html", map[string]any{"SiteTitle": "Family Map", "HasPeople": true}, "Family Map"},
		{"login.html", map[string]any{"Error": "bad", "SiteTitle": "Family Map"}, "Family Map Admin"},
		{"admin.html", map[string]any{"Username": "dad", "SiteTitle": "Family Map"}, "Family Map"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := tc.data
			if data == nil {
				data = make(map[string]any)
			}
			data["Layout"] = map[string]any{
				"Title": tc.name,
			}
			var buf bytes.Buffer
			if err := tmpl.Execute(&buf, tc.name, data); err != nil {
				t.Fatalf("execute %s: %v", tc.name, err)
			}
			out := buf.String()
			if !strings.Contains(out, "<!doctype html>") {
				t.Fatalf("%s: missing doctype", tc.name)
			}
			if !strings.Contains(out, tc.contains) {
				t.Fatalf("%s: missing %q\noutput:\n%s", tc.name, tc.contains, out)
			}
		})
	}
}
