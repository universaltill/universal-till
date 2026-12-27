package fiscal

import (
	"context"
	"errors"
	"testing"
)

type switchReader map[string]string

func (r switchReader) Get(_ context.Context, k string) (string, bool, error) {
	v, ok := r[k]
	return v, ok, nil
}

type keyErrReader struct{ key string }

func (e keyErrReader) Get(_ context.Context, k string) (string, bool, error) {
	if k == e.key {
		return "", false, errors.New("disk")
	}
	return map[string]string{KeyCloudRealSigning: "true", KeyCloudTestShop: "false"}[k], true, nil
}

// ut-docs#8924: only "switch on" AND "known not a test shop" allows it.
// Everything unknown is a no.
func TestRealSalesAllowed(t *testing.T) {
	for name, c := range map[string]struct {
		r    switchReader
		want bool
	}{
		"on, live shop":         {switchReader{KeyCloudRealSigning: "true", KeyCloudTestShop: "false"}, true},
		"on, test shop":         {switchReader{KeyCloudRealSigning: "true", KeyCloudTestShop: "true"}, false},
		"on, test shop unknown": {switchReader{KeyCloudRealSigning: "true"}, false},
		"on, test shop garbage": {switchReader{KeyCloudRealSigning: "true", KeyCloudTestShop: "no"}, false},
		"off":                   {switchReader{KeyCloudRealSigning: "false", KeyCloudTestShop: "false"}, false},
		"never received":        {switchReader{KeyCloudTestShop: "false"}, false},
		"garbage":               {switchReader{KeyCloudRealSigning: "TRUE", KeyCloudTestShop: "false"}, false},
	} {
		if got, err := RealSalesAllowed(context.Background(), c.r, "DE"); err != nil || got != c.want {
			t.Errorf("%s: got (%v, %v), want %v", name, got, err, c.want)
		}
	}
	for _, k := range []string{KeyCloudRealSigning, KeyCloudTestShop} {
		if ok, err := RealSalesAllowed(context.Background(), keyErrReader{k}, "DE"); err == nil || ok {
			t.Errorf("read error on %s: got (%v, %v), want an error", k, ok, err)
		}
	}
}
