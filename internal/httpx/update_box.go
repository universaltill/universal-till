package httpx

import (
	"html/template"
	"strings"
	"sync/atomic"
	"time"

	uiassets "github.com/universaltill/universal-till/web"
)

type updatedMark struct {
	mark  string
	until time.Time
}

var updatedMarkNow atomic.Pointer[updatedMark]

// SetUpdatedMark tells the update popup that this start is the first one after an
// update: mark is "version@when", said by the page once per mark, until until.
func SetUpdatedMark(mark string, until time.Time) {
	updatedMarkNow.Store(&updatedMark{mark: mark, until: until})
}

// UpdatedMark is "" when there is nothing to say.
func UpdatedMark() string {
	m := updatedMarkNow.Load()
	if m == nil || !time.Now().Before(m.until) {
		return ""
	}
	return m.mark
}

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
