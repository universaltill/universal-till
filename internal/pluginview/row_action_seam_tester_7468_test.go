package pluginview

import (
	"strings"
	"testing"
)

// ut-docs#7468 (Tester): in the sell overlay seam a plain table is valid,
// so the refusal of a row action there must come from the row-action rule
// itself (TestDecodeViewAnswer_RowActionRefusedInSeams_7468 only checks
// err != nil, which SeamSellIdentify's table ban would satisfy anyway).
func TestDecodeViewAnswer_RowActionSeamRuleItself_7468(t *testing.T) {
	ctx := testCtx
	ctx.Seam = SeamSellOverlay
	ctx.ViewSales = true
	if _, err := DecodeViewAnswer([]byte(doc(rowTable(""))), ctx); err != nil {
		t.Fatalf("control: a plain table in the sell overlay was refused: %v", err)
	}
	_, err := DecodeViewAnswer([]byte(doc(rowTable(","+goodRowAction))), ctx)
	const want = "a row action is not allowed in the sell.overlay seam"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
}
