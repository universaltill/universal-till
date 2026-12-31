package httpx

import (
	"html/template"
	"strings"

	uiassets "github.com/universaltill/universal-till/web"
)

// updateBoxHTML draws ui/partials/update_box.html on its own. A template func
// instead of an included partial: every renderer that parses base.html would
// otherwise need the file in its list, and setup.html has no layout.
func updateBoxHTML(funcs template.FuncMap) (template.HTML, error) {
	t, err := template.New("update_box.html").Funcs(funcs).ParseFS(uiassets.FS, "ui/partials/update_box.html")
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := t.Execute(&b, nil); err != nil {
		return "", err
	}
	return template.HTML(b.String()), nil
}
