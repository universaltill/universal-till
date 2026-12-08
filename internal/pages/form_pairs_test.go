package pages

import (
	"net/url"
	"reflect"
	"testing"
)

func TestFormPairsExcept(t *testing.T) {
	f := url.Values{"code": {"SVC"}, "mod": {"b", "a"}, "staff_id": {"x"}, "staff_skip": {"1"}}
	got := formPairsExcept(f, "staff_id", "staff_skip")
	want := []formPair{{"code", "SVC"}, {"mod", "b"}, {"mod", "a"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
