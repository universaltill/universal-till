package cloudsync

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ut-docs#8072: post decodes the {error:{code}} envelope into
// statusError.Code for 401, 403 and 409, and leaves it empty for 402/503.
func TestPostBody_DecodesCodeFor403And409(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusForbidden, "not_main_till"},
		{http.StatusConflict, "content_conflict"},
		{http.StatusPaymentRequired, ""},
		{http.StatusServiceUnavailable, ""},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(`{"data":null,"error":{"code":"` + map[bool]string{true: "not_main_till", false: "content_conflict"}[c.status == http.StatusForbidden] + `","message":"x"}}`))
		}))
		_, err := post(context.Background(), testCfg(srv.URL), "/v1/x", []byte(`{}`))
		srv.Close()
		var se *statusError
		if !errors.As(err, &se) {
			t.Fatalf("%d: err = %v, want statusError", c.status, err)
		}
		if se.Code != c.want {
			t.Fatalf("%d: Code = %q, want %q", c.status, se.Code, c.want)
		}
	}
}
