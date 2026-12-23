// Package templates loads HTML templates embedded at build time.
package templates

import (
	"embed"
	"fmt"
	"html/template"
	"io"
)

//go:embed *.html
var templateFS embed.FS

// Templates holds an isolated template set for each page.
type Templates struct {
	sets map[string]*template.Template
}

// Load parses the shared layout and creates an isolated template set for each page.
func Load() (*Templates, error) {
	layout, err := template.ParseFS(templateFS, "_layout.html")
	if err != nil {
		return nil, fmt.Errorf("parse layout: %w", err)
	}

	pages := []string{"index.html", "login.html", "admin.html"}
	partials, err := template.ParseFS(templateFS, "_*.html")
	if err != nil {
		return nil, fmt.Errorf("parse partials: %w", err)
	}

	sets := make(map[string]*template.Template, len(pages))
	for _, page := range pages {
		clone, err := layout.Clone()
		if err != nil {
			return nil, fmt.Errorf("clone layout for %s: %w", page, err)
		}
		// Add shared partials to every page set.
		for _, pt := range partials.Templates() {
			if pt.Tree == nil || pt.Tree.Name == "" {
				continue
			}
			if _, err := clone.AddParseTree(pt.Tree.Name, pt.Tree); err != nil {
				return nil, fmt.Errorf("add partial %s to %s: %w", pt.Tree.Name, page, err)
			}
		}
		pageTmpl, err := clone.ParseFS(templateFS, page)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", page, err)
		}
		sets[page] = pageTmpl
	}

	return &Templates{sets: sets}, nil
}

// Execute renders the named page using the shared layout.
func (t *Templates) Execute(w io.Writer, name string, data any) error {
	tmpl, ok := t.sets[name]
	if !ok {
		return fmt.Errorf("template %s not found", name)
	}
	return tmpl.ExecuteTemplate(w, "layout", data)
}
