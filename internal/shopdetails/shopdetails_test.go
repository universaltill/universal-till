package shopdetails

import (
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// expand turns the fixture shorthand "@N:s" into s repeated N times.
func expand(t *testing.T, v string) string {
	t.Helper()
	if !strings.HasPrefix(v, "@") {
		return v
	}
	n, s, ok := strings.Cut(v[1:], ":")
	if !ok {
		t.Fatalf("bad shorthand %q", v)
	}
	c, err := strconv.Atoi(n)
	if err != nil {
		t.Fatalf("bad shorthand %q", v)
	}
	return strings.Repeat(s, c)
}

// The shared table (testdata/normalize_cases.json, copied into ut-cloud):
// the till refuses exactly what the cloud would refuse.
func TestNormalizeSharedFixtures(t *testing.T) {
	raw, err := os.ReadFile("testdata/normalize_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Cases []struct {
			Name, Field, In, Want string
			OK                    bool
		}
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	if len(fx.Cases) < 20 {
		t.Fatalf("only %d cases loaded", len(fx.Cases))
	}
	for _, c := range fx.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var d Details
			if !d.Set(c.Field, expand(t, c.In)) {
				t.Fatalf("unknown field %q", c.Field)
			}
			out, field, err := Normalize(d)
			if c.OK {
				if err != nil {
					t.Fatalf("refused (%s: %v), want accepted", field, err)
				}
				if got := out.Get(c.Field); got != expand(t, c.Want) {
					t.Fatalf("stored %q, want %q", got, expand(t, c.Want))
				}
				return
			}
			if err == nil {
				t.Fatalf("accepted %q, want refused", out.Get(c.Field))
			}
			if field != c.Field {
				t.Fatalf("refusal names field %q, want %q", field, c.Field)
			}
		})
	}
}

func TestFieldsOrderAndKeys(t *testing.T) {
	want := []string{"street", "number", "postcode", "contact_name", "phone", "email", "website"}
	if !reflect.DeepEqual(Fields, want) {
		t.Fatalf("Fields = %v, want %v", Fields, want)
	}
	for _, f := range Fields {
		if SettingKey(f) != "shop.details."+f {
			t.Fatalf("SettingKey(%q) = %q", f, SettingKey(f))
		}
	}
}

// settings is a map-backed getter.
type settings map[string]string

func (s settings) get(k string) string { return s[k] }

// ADR-0238 d2 / architect §2.4: the shop_details report block.
func TestReport(t *testing.T) {
	cases := []struct {
		name     string
		in       settings
		want     map[string]any // nil = omitted
		withdraw bool
	}{
		{"never decided", settings{KeyStreet: "Market Street"}, nil, false},
		{"sharing on, filled fields only", settings{
			KeySharing: SharingOn, KeyNoticeVersion: NoticeVersion,
			KeyStreet: "Market Street", KeyPhone: "+44 113 496 0000", KeyEmail: "",
		}, map[string]any{
			"sharing": "on", "notice_version": NoticeVersion,
			"values": map[string]string{"street": "Market Street", "phone": "+44 113 496 0000"},
		}, false},
		{"sharing on, an invalid stored value is left out", settings{
			KeySharing: SharingOn, KeyNoticeVersion: NoticeVersion,
			KeyStreet: "Market Street", KeyEmail: "not an email",
		}, map[string]any{
			"sharing": "on", "notice_version": NoticeVersion,
			"values": map[string]string{"street": "Market Street"},
		}, false},
		{"sharing on, nothing filled", settings{KeySharing: SharingOn, KeyNoticeVersion: NoticeVersion}, nil, false},
		{"off with a pending withdrawal", settings{
			KeySharing: SharingOff, KeyNoticeVersion: NoticeVersion, KeyWithdrawPending: "true",
			KeyStreet: "Market Street",
		}, map[string]any{"sharing": "off", "notice_version": NoticeVersion}, true},
		{"off and acked", settings{KeySharing: SharingOff, KeyNoticeVersion: NoticeVersion, KeyStreet: "Market Street"}, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, withdraw := Report(c.in.get)
			if withdraw != c.withdraw {
				t.Fatalf("withdraw = %v, want %v", withdraw, c.withdraw)
			}
			if c.want == nil {
				if got != nil {
					t.Fatalf("report = %v, want omitted", got)
				}
				return
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("report = %#v, want %#v", got, c.want)
			}
		})
	}
}

// StripValues keeps a withdrawal and drops shared values (the stop switch).
func TestStripValues(t *testing.T) {
	on := map[string]any{"sharing": "on", "notice_version": NoticeVersion, "values": map[string]string{"street": "x"}}
	if got := StripValues(on); got != nil {
		t.Fatalf("stopped sharing report = %v, want nil", got)
	}
	off := map[string]any{"sharing": "off", "notice_version": NoticeVersion}
	if got := StripValues(off); !reflect.DeepEqual(got, off) {
		t.Fatalf("withdrawal = %v, want kept", got)
	}
}

func TestMissing(t *testing.T) {
	full := Details{Street: "High St", Number: "1", Postcode: "M1 1AE", ContactName: "A", Phone: "0161", Email: "a@b.co"}
	if got := Missing("GB", "Manchester", full); len(got) != 0 {
		t.Fatalf("complete form reported %v", got)
	}
	// Website is optional.
	if got := Missing("GB", "Manchester", full); len(got) != 0 {
		t.Fatal("website must be optional")
	}
	got := Missing("", " ", Details{Street: "x", Phone: "1"})
	want := []string{"country", "postcode", "number", "city", "contact_name", "email"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Missing = %v, want %v", got, want)
	}
}
