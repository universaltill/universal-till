package reportlib

import (
	"context"
	"fmt"
	"math"
	"strconv"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/reportspec"
)

// Rollup is one (business date, till) sales rollup in the shape the till
// uploads to the cloud (cloudsync's salesAggregateUpload; only the fields a
// report reads). The sales datasets' facts are derived from it by RollupFacts,
// the same way ut-cloud's reportdata loader derives them from the stored
// upload, so a report shows the same figures on the till and in my.
// (ADR-0280 §3.5). Both sides test against reportspec/testdata/rollup_day*.json.
type Rollup struct {
	BusinessDate    string          `json:"business_date"`
	TillID          string          `json:"till_id"`
	Hourly          []RollupHour    `json:"hourly"`
	ByStaff         []RollupStaff   `json:"by_staff"`
	ByItemCategory  []RollupItem    `json:"by_item_category"`
	ByPaymentMethod []RollupPayment `json:"by_payment_method"`
	ByVATRate       []RollupVAT     `json:"by_vat_rate"`
	RefundCount     int             `json:"refund_count"`
	VoidCount       int             `json:"void_count"`
	NoSaleCount     int             `json:"no_sale_count"`
	DiscountCount   int             `json:"discount_count"`
}

type RollupHour struct {
	Hour          int   `json:"hour"`
	NetSalesMinor int64 `json:"net_sales_minor"`
	SalesCount    int   `json:"sales_count"`
}

type RollupStaff struct {
	StaffID       string  `json:"staff_id"`
	StaffName     string  `json:"staff_name"`
	NetSalesMinor int64   `json:"net_sales_minor"`
	RefundedMinor int64   `json:"refunded_minor"`
	Qty           float64 `json:"qty"`
	LineCount     int     `json:"line_count"`
}

type RollupItem struct {
	ItemOrCategoryID string `json:"item_or_category_id"`
	Qty              int    `json:"qty"`
	// SalesMinor is the item's sale lines minus its refund lines, VAT-inclusive
	// (catalogue v2). The till always has it; nil only in a rollup written
	// before the field existed, which then yields no sales_minor.
	SalesMinor *int64 `json:"sales_minor,omitempty"`
}

type RollupPayment struct {
	Method      string `json:"method"`
	AmountMinor int64  `json:"amount_minor"`
	TipsMinor   int64  `json:"tips_minor"`
}

type RollupVAT struct {
	RateBasisPoints int   `json:"rate_basis_points"`
	NetMinor        int64 `json:"net_minor"`
	VATMinor        int64 `json:"vat_minor"`
}

// ItemIndex names the items a rollup counts by id (the till's own catalogue).
type ItemIndex = map[string]data.ReportItem

// What an item the catalogue no longer has, and an item with no category, are
// called (the cloud's names for the same cases).
const (
	UnknownItem   = "(unknown item)"
	Uncategorised = "uncategorised"
)

// itemFact resolves an item id to its name and category.
func itemFact(idx ItemIndex, id string) (name, catID, catName string) {
	it, ok := idx[id]
	if !ok {
		return UnknownItem, Uncategorised, Uncategorised
	}
	if it.CategoryID == "" || it.Category == "" {
		return it.Name, Uncategorised, Uncategorised
	}
	return it.Name, it.CategoryID, it.Category
}

// RollupFacts turns one rollup into dataset's facts. uses names the dimensions
// the report groups or filters by: the sales dataset is read per hour only
// when the report uses hour (the day's counts do not exist per hour), and
// carries the till only when the report uses it. items, when not nil, adds the
// item's name and category to sales_items facts. An unknown dataset gives no
// facts.
func RollupFacts(dataset string, uses map[string]bool, r Rollup, items ItemIndex) []reportspec.Fact {
	day := r.BusinessDate
	var facts []reportspec.Fact
	switch dataset {
	case "sales":
		base := func() map[string]string {
			d := map[string]string{"day": day}
			if uses["till"] {
				d["till"] = r.TillID
			}
			return d
		}
		if uses["hour"] {
			for _, h := range r.Hourly {
				dims := base()
				dims["hour"] = fmt.Sprintf("%02d", h.Hour)
				facts = append(facts, reportspec.Fact{Dims: dims, Measures: map[string]int64{
					"net_sales_minor": h.NetSalesMinor, "sales_count": int64(h.SalesCount)}})
			}
			return facts
		}
		var net, cnt int64
		for _, h := range r.Hourly {
			net += h.NetSalesMinor
			cnt += int64(h.SalesCount)
		}
		return []reportspec.Fact{{Dims: base(), Measures: map[string]int64{
			"net_sales_minor": net, "sales_count": cnt, "refund_count": int64(r.RefundCount), "void_count": int64(r.VoidCount),
			"no_sale_count": int64(r.NoSaleCount), "discount_count": int64(r.DiscountCount)}}}
	case "sales_items":
		for _, it := range r.ByItemCategory {
			f := reportspec.Fact{Dims: map[string]string{"day": day, "item": it.ItemOrCategoryID, "till": r.TillID},
				Measures: map[string]int64{"units_sold": int64(it.Qty)}}
			if it.SalesMinor != nil {
				f.Measures["sales_minor"] = *it.SalesMinor
			}
			if items != nil {
				name, catID, catName := itemFact(items, it.ItemOrCategoryID)
				f.Dims["category"] = catID
				f.Names = map[string]string{"item": name, "category": catName}
			}
			facts = append(facts, f)
		}
	case "sales_payments":
		for _, p := range r.ByPaymentMethod {
			facts = append(facts, reportspec.Fact{Dims: map[string]string{"day": day, "payment_method": p.Method, "till": r.TillID},
				Measures: map[string]int64{"amount_minor": p.AmountMinor, "tips_minor": p.TipsMinor}})
		}
	case "sales_vat":
		for _, v := range r.ByVATRate {
			facts = append(facts, reportspec.Fact{Dims: map[string]string{"day": day, "tax_rate": strconv.Itoa(v.RateBasisPoints), "till": r.TillID},
				Measures: map[string]int64{"net_ex_vat_minor": v.NetMinor, "vat_minor": v.VATMinor}})
		}
	case "sales_staff":
		// The library reads sales_staff straight from the lines (it also shows
		// Nobody and the roster's current names); this is the rollup's view,
		// kept so the shared fixture covers the dataset on both sides.
		for _, st := range r.ByStaff {
			facts = append(facts, reportspec.Fact{
				Dims: map[string]string{"day": day, "staff": st.StaffID}, Names: map[string]string{"staff": st.StaffName},
				Measures: map[string]int64{"net_sales_minor": st.NetSalesMinor, "refunded_minor": st.RefundedMinor,
					"units_sold": int64(math.Round(st.Qty)), "line_count": int64(st.LineCount)}})
		}
	}
	return facts
}

// BuildRollup reads one (day, till) rollup from the till's own sales with the
// queries the cloud upload uses (cloudsync.buildSalesAggregate), so the two
// agree by construction; cloudsync's TestReportRollup_SameAsUploadBody holds
// them together. selfTill is the key of a sale that names no till.
func BuildRollup(ctx context.Context, repo *data.POSRepo, k data.SalesAggregateKey, selfTill string) (Rollup, error) {
	r, err := buildRollupPart(ctx, repo, k, selfTill, false)
	if err != nil {
		return r, err
	}
	v, err := buildRollupPart(ctx, repo, k, selfTill, true)
	r.ByVATRate = v.ByVATRate
	return r, err
}

// buildRollupPart reads the VAT bands (vat) or everything else: the two come
// from different reads, and a report needs only one of them.
func buildRollupPart(ctx context.Context, repo *data.POSRepo, k data.SalesAggregateKey, selfTill string, vat bool) (Rollup, error) {
	r := Rollup{BusinessDate: k.BusinessDate, TillID: k.TillID, Hourly: []RollupHour{}, ByStaff: []RollupStaff{},
		ByItemCategory: []RollupItem{}, ByPaymentMethod: []RollupPayment{}, ByVATRate: []RollupVAT{}}
	if vat {
		sales, err := repo.SalesForTaxBandsForTill(ctx, k.BusinessDate, k.TillID, selfTill)
		if err != nil {
			return r, err
		}
		// The Z report's own per-sale banding.
		for _, b := range pos.EODTaxBandsFromSales(sales) {
			r.ByVATRate = append(r.ByVATRate, RollupVAT{RateBasisPoints: b.RateBP, NetMinor: b.Net, VATMinor: b.Tax})
		}
		return r, nil
	}
	agg, err := repo.SalesAggregateForTill(ctx, k.BusinessDate, k.TillID, selfTill, false)
	if err != nil {
		return r, err
	}
	r.RefundCount, r.VoidCount, r.NoSaleCount, r.DiscountCount = agg.RefundCount, agg.VoidCount, agg.NoSaleCount, agg.DiscountCount
	for _, h := range agg.Hourly {
		r.Hourly = append(r.Hourly, RollupHour{Hour: h.Hour, NetSalesMinor: h.Net.Minor(), SalesCount: h.Count})
	}
	for _, st := range agg.Staff {
		r.ByStaff = append(r.ByStaff, RollupStaff{StaffID: st.StaffID, StaffName: st.Name, NetSalesMinor: st.Net.Minor(),
			RefundedMinor: st.Refunded.Minor(), Qty: st.Qty, LineCount: st.Lines})
	}
	for _, it := range agg.Items {
		// Whole units per day, as the upload rounds them.
		net := it.Net.Minor()
		r.ByItemCategory = append(r.ByItemCategory, RollupItem{ItemOrCategoryID: it.ItemID, Qty: int(math.Round(it.Qty)), SalesMinor: &net})
	}
	for _, p := range agg.Payments {
		r.ByPaymentMethod = append(r.ByPaymentMethod, RollupPayment{Method: p.Method, AmountMinor: p.Amount.Minor(), TipsMinor: p.Tips.Minor()})
	}
	return r, nil
}
