package data

import (
	"reflect"
	"strings"
	"testing"
)

// ut-docs#8120: the shared customer field rules (import and the till's form).
func TestInvalidCustomerFields_MatchesImportRules(t *testing.T) {
	ok := CustomerFields{Name: "Zoë", Email: "z@example.com", Phone: "07700 900123", Address: "1 High Street", Postcode: "AB1 2CD"}
	with := func(f func(*CustomerFields)) CustomerFields { c := ok; f(&c); return c }
	cases := []struct {
		name string
		in   CustomerFields
		want []string
	}{
		{"valid", ok, nil},
		{"only name", CustomerFields{Name: "Zoë"}, nil},
		{"blank name", with(func(c *CustomerFields) { c.Name = "" }), []string{"name"}},
		{"name 201", with(func(c *CustomerFields) { c.Name = strings.Repeat("é", 201) }), []string{"name"}},
		{"name 200", with(func(c *CustomerFields) { c.Name = strings.Repeat("é", 200) }), nil},
		{"name tab", with(func(c *CustomerFields) { c.Name = "a\tb" }), []string{"name"}},
		{"name newline", with(func(c *CustomerFields) { c.Name = "a\nb" }), []string{"name"}},
		{"email a@", with(func(c *CustomerFields) { c.Email = "a@" }), []string{"email"}},
		{"email @b", with(func(c *CustomerFields) { c.Email = "@b" }), []string{"email"}},
		{"email no at", with(func(c *CustomerFields) { c.Email = "ab" }), []string{"email"}},
		{"email space", with(func(c *CustomerFields) { c.Email = "a b@c" }), []string{"email"}},
		{"email 255", with(func(c *CustomerFields) { c.Email = strings.Repeat("a", 250) + "@b.cd" }), []string{"email"}},
		{"email control", with(func(c *CustomerFields) { c.Email = "a\x01@b" }), []string{"email"}},
		{"phone no digit", with(func(c *CustomerFields) { c.Phone = "abc" }), []string{"phone"}},
		{"phone 41", with(func(c *CustomerFields) { c.Phone = strings.Repeat("1", 41) }), []string{"phone"}},
		{"phone control", with(func(c *CustomerFields) { c.Phone = "1\x02" }), []string{"phone"}},
		{"address 501", with(func(c *CustomerFields) { c.Address = strings.Repeat("a", 501) }), []string{"address"}},
		{"address newline ok", with(func(c *CustomerFields) { c.Address = "1 High St\nTown" }), nil},
		{"postcode 17", with(func(c *CustomerFields) { c.Postcode = strings.Repeat("a", 17) }), []string{"postcode"}},
		{"several", CustomerFields{Name: "", Email: "x", Postcode: strings.Repeat("a", 17)}, []string{"name", "email", "postcode"}},
	}
	for _, c := range cases {
		if got := InvalidCustomerFields(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
