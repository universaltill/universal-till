package catalogpull

import "testing"

// A cloud-managed shop: the option's tax code comes with the feed. A feed row
// without the field (an older cloud) keeps the code, null clears it.
func TestPullOptionTaxCode(t *testing.T) {
	h := newHarness(t)
	tax := func() string {
		return h.list(`SELECT COALESCE(tax_code_id, '-') FROM item_modifier_options WHERE group_id = ? ORDER BY sort_order`, cGroup)
	}
	pull := func(step, want string) {
		t.Helper()
		if _, err := h.run(); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got := tax(); got != want {
			t.Fatalf("%s: tax codes %q, want %q", step, got, want)
		}
	}
	with := func(o map[string]any, code any) map[string]any { o["tax_code_cloud_id"] = code; return o }
	h.feed.add(taxRow(1))
	h.feed.add(
		groupRow(cGroup, 2, "Milk", with(opt(1, "Oat", 0, true), cTax), opt(2, "Cow", 0, true)))
	pull("first", cTax+",-")
	h.feed.add(groupRow(cGroup, 3, "Milk", opt(1, "Oat", 50, true), opt(2, "Cow", 0, true)))
	pull("a feed that does not know the field", cTax+",-")
	h.feed.add(groupRow(cGroup, 4, "Milk", with(opt(1, "Oat", 50, true), nil), opt(2, "Cow", 0, true)))
	pull("cleared", "-,-")
	h.feed.add(groupRow(cGroup, 5, "Milk", with(opt(1, "Oat", 50, true), cUnknown), opt(2, "Cow", 0, true)))
	pull("a code the till does not have", "-,-")

	// A code that is switched off in the shop's catalogue: the group comes with
	// it, as an item does, and the option keeps charging it.
	off := taxRow(6)
	off.Data["active"] = false
	h.feed.add(off)
	h.feed.add(groupRow(cGroup, 7, "Milk", with(opt(1, "Oat", 50, true), cTax), opt(2, "Cow", 0, true), opt(3, "Soy", 0, true)))
	pull("a code that is off", cTax+",-,-")
}
