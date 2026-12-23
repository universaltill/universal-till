package reports_test

import (
	"testing"

	"github.com/universaltill/universal-till/internal/reportlib"
	"github.com/universaltill/universal-till/reports"
)

// A packed template whose dataset the till cannot read would ship as "Needs a
// till update" on the very release that carries it.
func TestTemplates_EveryDatasetHasALoader(t *testing.T) {
	all, err := reports.Templates()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range all {
		if !reportlib.HasLoader(d.Spec.Dataset) {
			t.Errorf("template %s: dataset %s has no loader on the till", d.ID, d.Spec.Dataset)
		}
	}
}
