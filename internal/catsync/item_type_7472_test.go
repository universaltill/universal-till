package catsync

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/universaltill/universal-till/internal/catalogtypes"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7472: a row may say item_type; an import never changes an item's
// type, and a gift voucher is never goods.

const voucherRow = `{"external_id":"v1","name":"Gutschein","price_minor":0,"item_type":"gift_voucher","stock_qty":5,"age_restricted":true}`

func TestRun_GiftVoucherRowCreatesVoucherWithoutStock(t *testing.T) {
	sqlDB := openDB(t)
	res := run(t, sqlDB, true, voucherRow)
	wantCounts(t, res, 1, 0, 0, 0)
	it := itemOf(t, sqlDB, "v1")
	if it.ItemType != catalogtypes.ItemTypeGiftVoucher || !it.StockUntracked || it.BasePrice != 0 || it.AgeRestricted {
		t.Fatalf("item = type %q untracked %v price %d age %v", it.ItemType, it.StockUntracked, it.BasePrice, it.AgeRestricted)
	}
	if n := count(t, sqlDB, "SELECT COUNT(*) FROM stock_movements WHERE item_id = ?", linkedItem(t, sqlDB, "v1")); n != 0 {
		t.Fatalf("stock movements = %d, want 0", n)
	}
	if res.GiftVouchers != 1 || res.Samples[0].ItemType != catalogtypes.ItemTypeGiftVoucher {
		t.Fatalf("GiftVouchers = %d, sample %+v", res.GiftVouchers, res.Samples[0])
	}
}

func TestRun_GiftVoucherPreviewWritesNothing(t *testing.T) {
	sqlDB := openDB(t)
	res := run(t, sqlDB, false, voucherRow)
	wantCounts(t, res, 1, 0, 0, 0)
	if res.GiftVouchers != 1 || res.Samples[0].ItemType != catalogtypes.ItemTypeGiftVoucher {
		t.Fatalf("GiftVouchers = %d, sample %+v", res.GiftVouchers, res.Samples[0])
	}
	if n := itemCount(t, sqlDB); n != 0 {
		t.Fatalf("preview wrote %d items", n)
	}
}

func TestRun_RowWithoutItemTypeIsStandard(t *testing.T) {
	sqlDB := openDB(t)
	res := run(t, sqlDB, true, `{"external_id":"s1","name":"Mug","price_minor":500}`)
	wantCounts(t, res, 1, 0, 0, 0)
	if it := itemOf(t, sqlDB, "s1"); it.ItemType != catalogtypes.ItemTypeStandard {
		t.Fatalf("type = %q, want standard", it.ItemType)
	}
	if res.GiftVouchers != 0 || res.Samples[0].ItemType != "" {
		t.Fatalf("GiftVouchers = %d, sample %+v", res.GiftVouchers, res.Samples[0])
	}
}

func TestParseRow_ItemTypeInvalid(t *testing.T) {
	_, ext, is := parseRow(json.RawMessage(`{"external_id":"a","name":"x","price_minor":1,"item_type":"ticket"}`))
	if is.Code != IssueItemTypeInvalid || ext != "a" {
		t.Fatalf("code = %q ext %q, want %q", is.Code, ext, IssueItemTypeInvalid)
	}
	for _, ok := range []string{`""`, `" "`, `"standard"`, `" gift_voucher "`} {
		if _, _, is := parseRow(json.RawMessage(`{"external_id":"a","name":"x","price_minor":1,"item_type":` + ok + `}`)); !is.none() {
			t.Errorf("item_type %s refused: %q", ok, is.Code)
		}
	}
	// Case-sensitive.
	if _, _, is := parseRow(json.RawMessage(`{"external_id":"a","name":"x","price_minor":1,"item_type":"Gift_Voucher"}`)); is.Code != IssueItemTypeInvalid {
		t.Errorf("Gift_Voucher: code %q", is.Code)
	}
}

func TestRun_InvalidItemTypeRowIsIssueOthersApply(t *testing.T) {
	sqlDB := openDB(t)
	res := run(t, sqlDB, true,
		`{"external_id":"t1","name":"Ticket","price_minor":100,"item_type":"ticket"}`,
		`{"external_id":"s1","name":"Mug","price_minor":500}`)
	wantCounts(t, res, 1, 0, 0, 1)
	if res.Samples[0].IssueCode != IssueItemTypeInvalid {
		t.Fatalf("sample = %+v", res.Samples[0])
	}
}

func TestRun_GiftVoucherReRunIsUnchanged(t *testing.T) {
	sqlDB := openDB(t)
	run(t, sqlDB, true, voucherRow)
	res := run(t, sqlDB, true, voucherRow)
	wantCounts(t, res, 0, 0, 1, 0)
	if res.GiftVouchers != 0 {
		t.Fatalf("GiftVouchers = %d, want 0 on a re-run", res.GiftVouchers)
	}
}

func TestRun_GiftVoucherRowMatchingStandardItemIsMismatch(t *testing.T) {
	for _, commit := range []bool{false, true} {
		sqlDB := openDB(t)
		id := seedItem(t, sqlDB, "Local", "L-1", "5000000000017")
		row := `{"external_id":"v1","name":"Gutschein","price_minor":0,"item_type":"gift_voucher","barcodes":["5000000000017"]}`
		res := run(t, sqlDB, commit, row)
		wantCounts(t, res, 0, 0, 0, 1)
		if res.Samples[0].IssueCode != IssueItemTypeMismatch {
			t.Fatalf("commit=%v sample = %+v", commit, res.Samples[0])
		}
		it, _, err := data.NewCatalogRepo(sqlDB).GetItem(context.Background(), id)
		if err != nil || it.ItemType != catalogtypes.ItemTypeStandard || it.BasePrice != 100 || it.Name != "Local" {
			t.Fatalf("commit=%v item changed: %+v %v", commit, it, err)
		}
		if _, ok, _ := data.NewImportSourceLinkRepo().LocalID(context.Background(), sqlDB, testSource, "items", "v1"); ok {
			t.Fatalf("commit=%v: a link was written", commit)
		}
	}
}

func TestRun_StandardRowMatchingVoucherIsMismatch(t *testing.T) {
	sqlDB := openDB(t)
	run(t, sqlDB, true, voucherRow)
	res := run(t, sqlDB, true, `{"external_id":"v1","name":"Renamed","price_minor":900,"item_type":"standard"}`)
	wantCounts(t, res, 0, 0, 0, 1)
	if res.Samples[0].IssueCode != IssueItemTypeMismatch {
		t.Fatalf("sample = %+v", res.Samples[0])
	}
	if it := itemOf(t, sqlDB, "v1"); it.ItemType != catalogtypes.ItemTypeGiftVoucher || it.Name != "Gutschein" {
		t.Fatalf("item changed: %+v", it)
	}
}

func TestRun_AbsentItemTypeOnVoucherLeavesTypeAndIgnoresGoodsFields(t *testing.T) {
	sqlDB := openDB(t)
	run(t, sqlDB, true, voucherRow)
	res := run(t, sqlDB, true, `{"external_id":"v1","name":"Gutschein","price_minor":2500,"stock_qty":9,"age_restricted":true,"net_quantity_value":750,"net_quantity_unit":"ml"}`)
	wantCounts(t, res, 0, 1, 0, 0)
	if len(res.Samples[0].Changes) != 1 || res.Samples[0].Changes[0] != "price" {
		t.Fatalf("changes = %v, want [price]", res.Samples[0].Changes)
	}
	it := itemOf(t, sqlDB, "v1")
	if it.ItemType != catalogtypes.ItemTypeGiftVoucher || it.AgeRestricted || it.BasePrice != 2500 || it.NetQuantityValue != nil || !it.StockUntracked {
		t.Fatalf("item = %+v", it)
	}
	if n := count(t, sqlDB, "SELECT COUNT(*) FROM stock_movements WHERE item_id = ?", linkedItem(t, sqlDB, "v1")); n != 0 {
		t.Fatalf("stock movements = %d, want 0", n)
	}
}

func TestRun_MismatchRowDoesNotClaim(t *testing.T) {
	sqlDB := openDB(t)
	seedItem(t, sqlDB, "Local", "L-1", "5000000000017")
	res := run(t, sqlDB, true,
		`{"external_id":"v1","name":"Gutschein","price_minor":0,"item_type":"gift_voucher","barcodes":["5000000000017"]}`,
		`{"external_id":"s1","name":"Local","price_minor":100,"barcodes":["5000000000017"]}`)
	// The second row links to the item (a "link" update): it is not blocked.
	wantCounts(t, res, 0, 1, 0, 1)
	for _, s := range res.Samples {
		if s.IssueCode == IssueBarcodeDuplicate || s.IssueCode == IssueItemAlreadyMatched {
			t.Fatalf("mismatch row claimed: %+v", s)
		}
	}
}
