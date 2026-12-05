package catalogtypes

import "testing"

func TestApplyItemTypeRules_GiftVoucherIsNeverGoods(t *testing.T) {
	v, u := int64(750), "ml"
	in := ItemInput{ItemType: ItemTypeGiftVoucher, IsWeighed: true, AgeRestricted: true, NetQuantityValue: &v, NetQuantityUnit: &u}
	ApplyItemTypeRules(&in)
	if !in.StockUntracked || in.IsWeighed || in.AgeRestricted || in.NetQuantityValue != nil || in.NetQuantityUnit != nil {
		t.Fatalf("voucher still goods: %+v", in)
	}
}

func TestApplyItemTypeRules_StandardUntouched(t *testing.T) {
	v, u := int64(750), "ml"
	in := ItemInput{ItemType: ItemTypeStandard, IsWeighed: true, AgeRestricted: true, NetQuantityValue: &v, NetQuantityUnit: &u}
	ApplyItemTypeRules(&in)
	if in.StockUntracked || !in.IsWeighed || !in.AgeRestricted || in.NetQuantityValue == nil || in.NetQuantityUnit == nil {
		t.Fatalf("standard item changed: %+v", in)
	}
	in = ItemInput{}
	ApplyItemTypeRules(&in)
	if in.StockUntracked {
		t.Fatalf("untyped item changed: %+v", in)
	}
}
