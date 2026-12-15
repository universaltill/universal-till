package pages

import (
	"net/http/httptest"
	"testing"
)

func TestRefundLinesForQuery(t *testing.T) {
	mk := func() []refundLineView {
		return []refundLineView{{Index: 0, Remaining: 2, Prefill: 2}, {Index: 1, Remaining: 1, Prefill: 1}, {Index: 2, Remaining: 3, Prefill: 3}}
	}
	cases := []struct {
		query string
		want  []float64
	}{
		{"", []float64{2, 1, 3}},
		{"?line=1", []float64{0, 1, 0}},
		{"?line=0", []float64{2, 0, 0}},
		{"?line=9", []float64{2, 1, 3}},
		{"?line=-1", []float64{2, 1, 3}},
		{"?line=abc", []float64{2, 1, 3}},
	}
	for _, c := range cases {
		got := refundLinesForQuery(httptest.NewRequest("GET", "/refund/1"+c.query, nil), mk())
		for i, w := range c.want {
			if got[i].Prefill != w {
				t.Errorf("query %q line %d: Prefill = %v, want %v", c.query, i, got[i].Prefill, w)
			}
		}
	}
}
