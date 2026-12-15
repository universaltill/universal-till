package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsBackgroundRequestMatchesTouch(t *testing.T) {
	cases := []struct {
		method, target string
		bg             bool
	}{
		{"GET", "/", false},
		{"POST", "/api/pos/scan", false},
		{"GET", "/ui/orders", true},
		{"GET", "/ui/kitchen-display/7", true},
		{"GET", "/plugin/x/page?_job=1", true},
		{"GET", "/api/pos/card-readers?poll=1", true},
		{"GET", "/api/pos/card-readers", false},
		{"GET", "/ui/tills/section/others?poll=1", true},
		{"GET", "/ui/tills/section/others", false},
	}
	for _, p := range backgroundPollPathList() {
		cases = append(cases, struct {
			method, target string
			bg             bool
		}{"GET", p, true})
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.target, nil)
		if got := IsBackgroundRequest(r); got != c.bg {
			t.Errorf("%s %s: IsBackgroundRequest = %v, want %v", c.method, c.target, got, c.bg)
		}
	}
	_ = http.MethodGet
}
