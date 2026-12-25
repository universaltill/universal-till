package cloudsync

import (
	"reflect"
	"testing"
)

// ut-docs#7757: the contract gained the optional order field `step`
// (ut-docs#4947). The cloud strips it for every till today; a till that gets
// it anyway takes the order and ignores the field: nothing it stores or does
// differs from the same order without `step`. Till PR 3150 later reads it
// into a Step field; everything else must still be unchanged then.
func TestDecodeChannelOrder_StepIsIgnored(t *testing.T) {
	want, bad := decodeChannelOrder(fixtureDirective(t))
	if bad != "" {
		t.Fatalf("fixture: %q", bad)
	}
	for _, step := range []string{"accepted", "picked", "packed", "shipped"} {
		d := fixtureDirective(t)
		d.Payload["step"] = step
		got, bad := decodeChannelOrder(d)
		if bad != "" {
			t.Fatalf("step %q refused the order: %q", step, bad)
		}
		if f := reflect.ValueOf(&got.ChannelOrderInput).Elem().FieldByName("Step"); f.IsValid() {
			f.SetZero() // read by till PR 3150 and later; not here
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("step %q changed the decoded order:\n got %+v\nwant %+v", step, got, want)
		}
	}
}
