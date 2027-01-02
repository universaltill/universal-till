package pages

import (
	"encoding/json"
	"html/template"
	"io/fs"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/numtext"
	"github.com/universaltill/universal-till/internal/pluginview"
)

// ut-docs#9013: a shared field pattern that accepts what the field's reader
// refuses turns a typed amount into 0 (window.utCurrency.toMinor). Each shared
// pattern is checked against its reader, compiled by Go and, as a browser
// compiles a pattern attribute, by node with the "v" flag.

type patternCase struct {
	Pattern string `json:"pattern"`
	Text    string `json:"text"`
	// read: the reader reads the text. overMax: it refuses it only for being
	// above httpx.MaxMoneyMinor, which no pattern can express.
	read, overMax bool
	label         string
}

// overMaxMoney: text is a well-formed amount that is only too large.
func overMaxMoney(text string, decimals int) bool {
	s := numtext.Latin(strings.TrimSpace(text), '.')
	s = strings.Replace(s, ",", ".", 1)
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > decimals {
		return false
	}
	n, ok := new(big.Int).SetString(whole+frac+strings.Repeat("0", decimals-len(frac)), 10)
	return ok && n.Sign() >= 0 && n.Cmp(big.NewInt(httpx.MaxMoneyMinor)) > 0
}

func checkPatternsInGoAndNode(t *testing.T, cases []patternCase) {
	t.Helper()
	node, _ := nodeAndUtCurrency(t)
	raw, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "patterns.js")
	script := "console.log(JSON.stringify(" + string(raw) + ".map(c => new RegExp('^(?:' + c.pattern + ')$', 'v').test(c.text))));\n"
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, file).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var inBrowser []bool
	if err := json.Unmarshal(out, &inBrowser); err != nil || len(inBrowser) != len(cases) {
		t.Fatalf("node output: %v\n%s", err, out)
	}
	for i, c := range cases {
		inGo := regexp.MustCompile("^(?:" + c.Pattern + ")$").MatchString(c.Text)
		if inGo != inBrowser[i] {
			t.Errorf("%s %q: pattern %q matches %v in Go, %v in a browser", c.label, c.Text, c.Pattern, inGo, inBrowser[i])
		}
		switch {
		case c.read && !inBrowser[i]:
			t.Errorf("%s %q: the reader reads it, the pattern %q refuses it", c.label, c.Text, c.Pattern)
		case !c.read && !c.overMax && inBrowser[i]:
			t.Errorf("%s %q: the pattern %q accepts it, the reader refuses it", c.label, c.Text, c.Pattern)
		}
	}
}

func TestSharedPatternsMatchTheReaders(t *testing.T) {
	chdirRoot(t)
	raw, err := os.ReadFile("internal/httpx/testdata/money_edges.json")
	if err != nil {
		t.Fatal(err)
	}
	var edges []struct {
		Text     string `json:"text"`
		Decimals int    `json:"decimals"`
		Locale   string `json:"locale"`
	}
	if err := json.Unmarshal(raw, &edges); err != nil || len(edges) < 134 {
		t.Fatalf("money_edges.json: %v (%d cases)", err, len(edges))
	}
	var cases []patternCase
	for _, e := range edges {
		_, err := httpx.ParseMoneyMajorIn(e.Text, e.Decimals, e.Locale)
		cases = append(cases, patternCase{
			Pattern: httpx.MoneyPatternLocalIn(e.Decimals, e.Locale), Text: e.Text,
			read: err == nil, overMax: err != nil && overMaxMoney(e.Text, e.Decimals),
			label: "money " + e.Locale,
		})
	}
	// Every grammar case through the percent pattern, whose reader is
	// ParsePercentBP.
	for _, e := range edges {
		_, err := httpx.ParsePercentBP(e.Text)
		cases = append(cases, patternCase{
			Pattern: httpx.PercentPatternLocal, Text: e.Text,
			read: err == nil, overMax: err != nil && overMaxMoney(e.Text, 2), label: "percent",
		})
	}
	// Quantities: the field is deliberately stricter than the reader (two
	// decimals, no comma), so the pattern is pinned by a table and whatever it
	// lets through must be read.
	quantity := []struct {
		text                        string
		whole, decimal, numberField bool
	}{
		{"3", true, true, true}, {"٣", true, true, true}, {"۴۵", true, true, true},
		{"١٫٥", false, true, true}, {"١.٥", false, true, true}, {"١,٥", false, false, true},
		{"١٬٠", false, false, false}, {"٤٥،٠", false, false, false}, {"٫", false, false, false},
		{"٤٫", false, false, false}, {"١٫٢٫٣", false, false, false}, {"٣٬٠٠٠", false, false, false},
		{"", false, false, false},
	}
	for _, q := range quantity {
		for _, f := range []struct {
			name    string
			pattern string
			want    bool
			signed  bool
		}{
			{"qtypattern 0", attrPattern(t, httpx.QuantityPatternAttr(0, false)), q.whole, false},
			{"qtypattern 2", attrPattern(t, httpx.QuantityPatternAttr(2, false)), q.decimal, false},
			{"qtypattern 0 signed", attrPattern(t, httpx.QuantityPatternAttr(0, true)), q.whole, true},
			{"qtypattern 2 signed", attrPattern(t, httpx.QuantityPatternAttr(2, true)), q.decimal, true},
			{"numberpattern", attrPattern(t, httpx.NumberPatternAttr()), q.numberField, true},
		} {
			texts := []string{q.text}
			if f.signed {
				texts = append(texts, "-"+q.text)
			}
			for _, text := range texts {
				read := false
				if f.name == "numberpattern" {
					s, err := pluginview.DecodeForm(map[string][]string{"_action": {"save"}, "_kind.n": {"number"}, "n": {text}}, 2, "GBP", "ar")
					read = err == nil && len(s.Invalid) == 0 && s.Values["n"] != nil
				} else {
					_, err := numtext.ParseQuantity(text)
					read = err == nil
				}
				if got := regexp.MustCompile("^(?:" + f.pattern + ")$").MatchString(text); got != f.want {
					t.Errorf("%s %q: pattern %q matches %v, want %v", f.name, text, f.pattern, got, f.want)
				}
				cases = append(cases, patternCase{Pattern: f.pattern, Text: text, read: f.want && read, label: f.name})
				if f.want && !read {
					t.Errorf("%s %q: the pattern accepts it, the reader refuses it", f.name, text)
				}
			}
		}
	}
	checkPatternsInGoAndNode(t, cases)
}

func attrPattern(t *testing.T, attr template.HTMLAttr) string {
	t.Helper()
	p, ok := strings.CutPrefix(string(attr), `pattern="`)
	p, ok2 := strings.CutSuffix(p, `"`)
	if !ok || !ok2 {
		t.Fatalf("not a bare pattern attribute: %s", attr)
	}
	return p
}

// typedField is one row of the registry of typed number fields. Funcs are the
// shared pattern functions on the tag, reader is who reads the typed text:
// "server", "browser" (a page script converts it first), or why it is exempt.
type typedField struct {
	funcs  string
	reader string
	count  int // tags with this key; 0 = 1
}

const (
	readServer  = "server"
	readBrowser = "browser"
	moneyFn     = "moneypatternlocal"
	percentFn   = "percentpatternlocal"
)

// Keyed "file|name, else id". A new text input that takes a number must be
// added here, with a shared pattern function; a "server" row also needs a
// posting case in TestTypedNumberFields_ServerFieldsReadOwnDigits.
var typedNumberFields = map[string]typedField{
	"pages/catalog.html|item-price":                                   {funcs: moneyFn, reader: readBrowser},
	"pages/catalog.html|netQuantityValue":                             {funcs: "qtypattern", reader: readServer},
	"pages/country_settings.html|tax_rate_pct":                        {funcs: percentFn, reader: readServer},
	"pages/index.html|tip-custom-input":                               {funcs: moneyFn, reader: readBrowser},
	"pages/index.html|amount":                                         {funcs: moneyFn, reader: readBrowser},
	"pages/index.html|tip":                                            {funcs: moneyFn, reader: readBrowser},
	"pages/index.html|change":                                         {funcs: moneyFn, reader: readBrowser},
	"pages/inventory.html|quantity":                                   {funcs: "qtypattern", reader: readServer},
	"pages/inventory.html|stock-cost":                                 {funcs: moneyFn, reader: readBrowser},
	"pages/menu.html|pfand-amount":                                    {funcs: moneyFn, reader: readBrowser},
	"pages/modifiers.html|priceDeltaMajor":                            {funcs: moneyFn, reader: readServer, count: 2},
	"pages/plugin_settings.html|takeaway_pct_{{ .TaxCodeID }}":        {funcs: percentFn, reader: readServer},
	"pages/plugin_settings.html|setting_{{ .Key }}":                   {funcs: percentFn + "," + moneyFn, reader: readServer},
	"pages/promotions.html|value_amount":                              {funcs: moneyFn, reader: readServer},
	"pages/promotions.html|value_percent":                             {funcs: percentFn, reader: readServer},
	"pages/refund.html|hand_total":                                    {funcs: moneyFn, reader: readServer},
	"pages/settings.html|percent":                                     {funcs: percentFn, reader: readServer},
	"pages/settings.html|fixed":                                       {funcs: moneyFn, reader: readServer},
	"pages/shifts.html|closing-cash":                                  {funcs: moneyFn, reader: readBrowser},
	"pages/shifts.html|skim-pounds":                                   {funcs: moneyFn, reader: readBrowser},
	"pages/shifts.html|adjust-pounds":                                 {funcs: moneyFn, reader: readBrowser},
	"pages/shifts.html|opening-cash":                                  {funcs: moneyFn, reader: readBrowser},
	"pages/tax_codes.html|rate":                                       {funcs: percentFn, reader: readServer},
	"pages/tax_codes.html|takeawayRate":                               {funcs: percentFn, reader: readServer},
	"pages/voucher_detail.html|new_balance":                           {funcs: moneyFn, reader: readServer},
	"pages/voucher_detail.html|amount":                                {funcs: moneyFn, reader: readServer},
	"partials/basket.html|discount":                                   {funcs: "qtypattern", reader: readServer},
	"partials/basket.html|qty":                                        {funcs: "qtypattern,qtypattern", reader: readServer},
	"partials/cash_given.html|given":                                  {funcs: moneyFn, reader: readServer},
	"partials/catalog_variants.html|cost":                             {funcs: moneyFn, reader: readServer},
	"partials/catalog_variants.html|":                                 {funcs: moneyFn, reader: readBrowser, count: 4},
	"partials/gift_voucher_popup.html|":                               {funcs: moneyFn, reader: readBrowser},
	"partials/payment_attention.html|provider_total":                  {funcs: moneyFn, reader: readServer, count: 2},
	"partials/pluginview/controls.html|{{ .Name }}":                   {funcs: moneyFn, reader: readServer},
	"partials/pluginview/controls.html|{{ .Name }}|qtypattern":        {funcs: "qtypattern", reader: readServer},
	"partials/pluginview/controls.html|{{ .Name }}|numberpattern":     {funcs: "numberpattern", reader: readServer},
	"partials/reports_tab_tips.html|tips-amount":                      {funcs: moneyFn, reader: readBrowser},
	"partials/reports_tab_yuzde_usulu.html|yuzde-collection-amount":   {funcs: moneyFn, reader: readBrowser},
	"partials/reports_tab_yuzde_usulu.html|yuzde-distribution-amount": {funcs: moneyFn, reader: readBrowser},

	// Exempt: not an amount or a quantity, or read without a pattern.
	"pages/catalog.html|barcode":                      {reader: "a barcode is an identifier"},
	"partials/catalog_variants.html|barcode":          {reader: "a barcode is an identifier", count: 2},
	"pages/fiscal_hw_export.html|admin_pin":           {reader: "PIN"},
	"pages/fiscal_hw_setup.html|admin_pin":            {reader: "PIN", count: 2},
	"pages/fiscal_hw_setup.html|admin_pin2":           {reader: "PIN"},
	"pages/fiscal_hw_setup.html|admin_last4":          {reader: "PIN", count: 2},
	"pages/fiscal_hw_setup.html|time_admin_last4":     {reader: "PIN", count: 2},
	"pages/fiscal_hw_setup.html|time_admin_pin":       {reader: "PIN"},
	"pages/fiscal_hw_setup.html|admin_puk":            {reader: "PUK"},
	"pages/fiscal_hw_setup.html|time_admin_puk":       {reader: "PUK"},
	"pages/fiscal_hw_unblock.html|puk":                {reader: "PUK"},
	"pages/fiscal_hw_unblock.html|new_pin":            {reader: "PIN"},
	"pages/fiscal_hw_unblock.html|new_pin2":           {reader: "PIN"},
	"pages/login.html|pin":                            {reader: "PIN"},
	"pages/login.html|pin_confirm":                    {reader: "PIN"},
	"pages/users.html|pin":                            {reader: "PIN"},
	"partials/elevation_prompt.html|override_pin":     {reader: "PIN"},
	"partials/tap_resolve.html|override_pin":          {reader: "PIN"},
	"pages/fiscal_provider.html|owner_pin":            {reader: "PIN", count: 3},
	"pages/fiscal_provider_connect.html|owner_pin":    {reader: "PIN", count: 5},
	"pages/fiscal_provider_easy.html|owner_pin":       {reader: "PIN", count: 2},
	"pages/login.html|manager_pin":                    {reader: "PIN"},
	"pages/pin.html|current_pin":                      {reader: "PIN"},
	"pages/pin.html|new_pin":                          {reader: "PIN"},
	"pages/pin.html|new_pin2":                         {reader: "PIN"},
	"pages/settings.html|manager_pin":                 {reader: "PIN", count: 2},
	"pages/setup.html|pin":                            {reader: "PIN"},
	"pages/setup.html|pin_confirm":                    {reader: "PIN"},
	"partials/pending_pairings.html|manager_pin":      {reader: "PIN"},
	"partials/power_panel.html|manager_pin":           {reader: "PIN"},
	"partials/tills_card_readers.html|manager_pin":    {reader: "PIN"},
	"partials/tills_pin_panel.html|override_pin":      {reader: "PIN"},
	"partials/tills_reader_requests.html|manager_pin": {reader: "PIN"},
	"partials/tills_reader_settings.html|manager_pin": {reader: "PIN"},
	"partials/update_box.html|":                       {reader: "PIN"},
	"partials/card_reader_picker.html|last4":          {reader: "card last four, an identifier"},
	"pages/refund.html|hand_slip":                     {reader: "a slip number, an identifier"},
	"pages/settings.html|presets":                     {reader: "tip presets list: its separator is a comma, follow-up"},
	"partials/stock_take_table.html|":                 {reader: "stock-take count: no pattern, read by parseCount"},
	"import_page.go|row_price_%d":                     {reader: "import price: no pattern, parseCorrectedPrice"},
}

var (
	inputTagRe      = regexp.MustCompile(`<input(?:\{\{[\s\S]*?\}\}|"[^"]*"|'[^']*'|[^>"'{]|\{)*>`)
	templateNoteRe  = regexp.MustCompile(`\{\{-?\s*/\*[\s\S]*?\*/\s*-?\}\}|<!--[\s\S]*?-->`)
	numericModeRe   = regexp.MustCompile(`\binputmode="(decimal|numeric)"`)
	patternFuncRe   = regexp.MustCompile(`\b(moneypatternlocal|percentpatternlocal|qtypattern|numberpattern|moneypattern)\b`)
	digitPatternRe  = regexp.MustCompile(`\bpattern="(\{\{[^}]*\}\})?\^?(-\?)?(\[0-9|\\d)`)
	inputTypeRe     = regexp.MustCompile(`\btype="([^"]*)"`)
	inputNameAttrRe = regexp.MustCompile(`\sname="((?:\{\{[^}]*\}\}|[^"{])*)"`)
	inputIDAttrRe   = regexp.MustCompile(`\sid="([^"]*)"`)
)

func TestTypedNumberFields_AreAllRegistered(t *testing.T) {
	chdirRoot(t)
	files := []string{"internal/pages/import_page.go"}
	if err := filepath.WalkDir("web/ui", func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() && strings.HasSuffix(p, ".html") {
			files = append(files, p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		short := filepath.Base(file)
		if strings.HasSuffix(file, ".html") {
			src = templateNoteRe.ReplaceAllString(src, "")
			short = strings.TrimPrefix(filepath.ToSlash(file), "web/ui/")
		}
		for _, tag := range inputTagRe.FindAllString(src, -1) {
			if m := inputTypeRe.FindStringSubmatch(tag); m != nil {
				switch m[1] {
				case "text", "password", "tel", "search":
				default:
					continue
				}
			}
			funcs := patternFuncRe.FindAllString(tag, -1)
			handWritten := digitPatternRe.MatchString(tag)
			if !numericModeRe.MatchString(tag) && len(funcs) == 0 && !handWritten {
				continue
			}
			ident := ""
			if m := inputNameAttrRe.FindStringSubmatch(tag); m != nil {
				ident = m[1]
			} else if m := inputIDAttrRe.FindStringSubmatch(tag); m != nil {
				ident = m[1]
			}
			key, got := short+"|"+ident, strings.Join(funcs, ",")
			// Core's plugin screen draws three kinds under one name.
			if strings.HasSuffix(short, "pluginview/controls.html") && got != moneyFn {
				key += "|" + got
			}
			row, ok := typedNumberFields[key]
			if !ok {
				t.Errorf("unregistered number field %q: %s", key, tag)
				continue
			}
			found[key]++
			if got != row.funcs {
				t.Errorf("%q: pattern functions %q, the registry says %q", key, got, row.funcs)
			}
			exempt := row.reader != readServer && row.reader != readBrowser
			if !exempt && (row.funcs == "" || handWritten) {
				t.Errorf("%q: a typed number field takes a shared pattern function, not a hand-written one: %s", key, tag)
			}
		}
	}
	for key, row := range typedNumberFields {
		want := max(row.count, 1)
		if found[key] != want {
			t.Errorf("registry row %q: %d fields found, want %d", key, found[key], want)
		}
	}
}
