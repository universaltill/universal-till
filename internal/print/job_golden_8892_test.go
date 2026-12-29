package print

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// ut-docs#8892 AC2: the bytes of English and Turkish jobs, captured from
// origin/main before any product change. They pin that a job without Arabic
// script keeps today's output byte for byte.

var updateJobGolden = flag.Bool("update-job-golden", false, "rewrite testdata/job_8892_*.escpos")

// golden8892Raster is a small hand-made GS v 0 block, so the goldens do not
// depend on any image encoder.
func golden8892Raster(fill byte) []byte {
	return []byte{0x1d, 0x76, 0x30, 0x00, 0x01, 0x00, 0x02, 0x00, fill, ^fill}
}

// golden8892Doc fills every Doc section.
func golden8892Doc(lang, charset string) Doc {
	w := map[string]string{
		"store": "Corner Shop", "addr": "1 Market Street", "test": "TEST SHOP - not a real receipt",
		"orderLabel": "Your order number", "meta": "Receipt R-000123", "meta2": "Served by the afternoon cashier with a rather long operator name",
		"item": "Filter coffee 250 g", "long": "Extra large oat milk latte with vanilla syrup and cinnamon",
		"sub": "1.00 excl. VAT, VAT 20.00%", "subtotal": "Subtotal", "tax": "VAT", "total": "TOTAL",
		"cash": "Cash", "change": "Change", "slip": "Card ending 4242 approved", "heading": "Gift vouchers",
		"voucher": "Gift voucher", "holder": "For: Sample", "balance": "New balance 35.00", "on": "Balance on 01/01/2031",
		"void": "VOID", "track": "Track your order", "thanks": "Thank you for your visit!",
	}
	if lang == "tr" {
		w = map[string]string{
			"store": "Köşe Dükkânı", "addr": "Çarşı Sokak No: 1", "test": "DENEME MAĞAZASI - gerçek fiş değildir",
			"orderLabel": "Sipariş numaranız", "meta": "Fiş R-000123", "meta2": "Öğleden sonra kasiyeri, oldukça uzun bir işletmen adı ile",
			"item": "Filtre kahve 250 g", "long": "Vanilya şurubu ve tarçınlı büyük boy yulaf sütlü ılık latte",
			"sub": "1,00 KDV hariç, KDV %20", "subtotal": "Ara toplam", "tax": "KDV", "total": "GENEL TOPLAM",
			"cash": "Nakit", "change": "Para üstü", "slip": "Kart sonu 4242 onaylandı", "heading": "Hediye çekleri",
			"voucher": "Hediye çeki", "holder": "Alıcı: Örnek", "balance": "Yeni bakiye 35,00", "on": "01/01/2031 bakiyesi",
			"void": "İPTAL", "track": "Siparişinizi takip edin", "thanks": "Ziyaretiniz için teşekkürler!",
		}
	}
	return Doc{
		StoreName: w["store"], Header: []string{w["addr"]}, TestLine: w["test"],
		OrderNo: "42", OrderLabel: w["orderLabel"],
		Meta: []string{w["meta"], w["meta2"]},
		Lines: []Line{
			{Name: w["item"], Qty: "2", Amount: "£9.00"},
			{Name: w["long"], Qty: "1", Amount: "€4.50", Sub: w["sub"]},
		},
		Totals:      []KV{{Label: w["subtotal"], Amount: "13.50"}, {Label: w["tax"], Amount: "2.70"}, {Label: w["total"], Amount: "16.20", Strong: true}},
		Payments:    []KV{{Label: w["cash"], Amount: "20.00"}, {Label: w["change"], Amount: "3.80"}},
		PaymentSlip: []string{w["slip"]},
		Vouchers: []VoucherBlock{
			{Label: w["voucher"], Amount: "25.00", Holder: w["holder"], Balance: w["balance"], BalanceLabel: w["on"], BalanceAmount: "35.00", Code: "GV-7K3P-Q2LM"},
			{Label: w["voucher"], Amount: "10.00", Void: w["void"], Code: "GV-VOID-0001"},
		},
		VoucherHeading: w["heading"],
		Barcode:        "R-000123", KickDrawer: true, DrawerPin: 5, Charset: charset,
		Logo: golden8892Raster(0xf0), TSEQR: golden8892Raster(0xaa), TrackingQR: golden8892Raster(0x55),
		TrackingCaption: w["track"], TrackingURL: "https://example.com/o/abc123",
		Footer: []string{w["thanks"]},
	}
}

func golden8892Jobs() map[string]Doc {
	return map[string]Doc{
		"en_utf8": golden8892Doc("en", "utf8"), "en_ascii": golden8892Doc("en", "ascii"), "en_cp858": golden8892Doc("en", "cp858"),
		"tr_utf8": golden8892Doc("tr", "utf8"), "tr_win1254": golden8892Doc("tr", "win1254"),
	}
}

func check8892Golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "job_8892_"+name+".escpos")
	if *updateJobGolden {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s: job bytes differ from origin/main", name)
	}
}

func TestJobGolden8892_TextPathUnchanged(t *testing.T) {
	for name, d := range golden8892Jobs() {
		check8892Golden(t, name, Render(d))
		check8892Golden(t, name, RenderJob(d))
		d.RTL = true // only a drawn job reads it
		check8892Golden(t, name, RenderJob(d))
	}
	k := sampleTicket()
	k.Charset = "utf8"
	check8892Golden(t, "kitchen_en", RenderKitchenTicket(k))
	check8892Golden(t, "voucher_en", RenderVoucherSlip(sampleSlip("GV-7K3P-Q2LM", "For Sample")))
}
