package print

import (
	"bytes"
	"strconv"
	"strings"
)

// KitchenTicket is one kitchen-facing order ticket (docs:
// arch/restaurant-phone-orders.md). It carries what a cook needs and nothing
// else: item names print large so they read across the line, quantities and
// modifiers/notes sit with each item, and there are NO prices — the kitchen
// cooks food, it doesn't handle money. Like Doc, the model is plain strings:
// callers translate labels and format the timestamp; this stays byte-testable.
type KitchenTicket struct {
	// Station is an optional header ("KITCHEN", "BAR", "GRILL") identifying
	// the printer/station this ticket routes to.
	Station string
	// OrderNo is the receipt/order number the ticket belongs to.
	OrderNo string
	// OrderLabel is the pre-translated word printed before OrderNo ("ORDER"
	// in English). Optional — defaults to "ORDER" at render time if the
	// caller doesn't set it, so existing callers/tests that don't care
	// about i18n keep working unchanged. Same "callers translate labels"
	// convention as OrderType/Timestamp below.
	OrderLabel string
	// OrderType is the pre-translated, display-ready order-type text (e.g.
	// "Takeaway" in the shop's configured locale) — dine-in / takeaway /
	// delivery / phone, printed upper-cased at render time. Empty for
	// dine-in (optional; prints nothing, a deliberate product decision —
	// ut-docs#261 — not a missing translation). Callers translate before
	// assigning; this package has no i18n dependency of its own and stays
	// byte-testable.
	OrderType string
	// Table is a table or tab label (optional).
	Table string
	// Timestamp is the pre-formatted time the order was placed.
	Timestamp string
	Items     []KitchenItem
	Charset   string // "utf8" (default), "ascii", "cp858", "win1250", "win1257", "win1253", or "win1254", as Doc.Charset

	// Delivery orders only (ut-docs#6988 T2); empty on a sale's ticket, which
	// then prints byte for byte as before. Source is the platform line under
	// the order type ("DELIVEROO via deliverect"). Note is the customer's
	// order note, printed in a box above the items under NoteLabel.
	Source    string
	Note      string
	NoteLabel string
}

// KitchenItem is one line of the order: a quantity, a name, and any
// modifiers/notes ("no onions", "extra hot", allergen flags) printed under it.
type KitchenItem struct {
	Qty       string // pre-formatted ("2")
	Name      string
	Modifiers []string
	// Mode (ut-docs#1181, ADR-0073) is the pre-translated per-line
	// dine-in/takeaway marker for a MIXED order only — printed under the
	// item like a modifier so the cook knows which cup gets a lid. Empty
	// (prints nothing, byte-identical to before) on every uniform sale,
	// whose single header line already says it all.
	Mode string
	// Note is a delivery line's customer note, boxed under the item
	// (ut-docs#6988 T2). Empty on a sale's ticket.
	Note string
}

// orderLabel returns t.OrderLabel, or "ORDER" if the caller left it unset —
// keeps existing/i18n-agnostic callers producing legible output.
func orderLabel(t KitchenTicket) string {
	if s := strings.TrimSpace(t.OrderLabel); s != "" {
		return s
	}
	return "ORDER"
}

// RenderKitchenTicket produces the ESC/POS byte stream for a kitchen ticket:
// a bold centred station/order header, each item in double-width type with its
// modifiers indented beneath, then a cut. No barcode, no totals, no drawer.
func RenderKitchenTicket(t KitchenTicket) []byte {
	var b bytes.Buffer
	enc := func(s string) []byte { return encodeText(s, t.Charset) }
	line := func(s string) {
		b.Write(enc(s))
		b.WriteByte('\n')
	}

	b.Write(cmdInit)
	if cmd := codepageSelectCmd(t.Charset); cmd != nil {
		b.Write(cmd) // once per ticket, before any text (ut-docs#1243)
	}

	b.Write(cmdAlignMid)
	b.Write(cmdBoldOn)
	if s := strings.TrimSpace(t.Station); s != "" {
		b.Write(cmdDoubleOn)
		line(clip(s, Width/2))
		b.Write(cmdDoubleOff)
	}
	if s := strings.TrimSpace(t.OrderNo); s != "" {
		// ut-docs#6663: the order number is what the kitchen calls out:
		// label on its own normal line, the number in double size below.
		line(clip(orderLabel(t), Width))
		b.Write(cmdDoubleOn)
		line(clip(s, Width/2)) // double-width halves the columns
		b.Write(cmdDoubleOff)
	}
	b.Write(cmdBoldOff)
	if s := strings.TrimSpace(t.OrderType); s != "" {
		// strings.ToUpper isn't Turkish-locale-aware (dotless/dotted I) —
		// a pre-existing cosmetic quirk, more reachable now that this can
		// carry real translated text, not just English. Not solved here.
		line(clip(strings.ToUpper(paperText(s)), Width)) // paperText first: ToUpper turns an invalid byte into U+FFFD (ut-docs#5847)
	}
	if s := strings.TrimSpace(t.Source); s != "" {
		line(clip(s, Width))
	}
	if s := strings.TrimSpace(t.Table); s != "" {
		line(clip(s, Width))
	}
	if s := strings.TrimSpace(t.Timestamp); s != "" {
		line(clip(s, Width))
	}
	b.Write(cmdAlignLeft)
	line(strings.Repeat("-", Width))
	if strings.TrimSpace(t.Note) != "" {
		noteBox(&b, enc, t.NoteLabel, t.Note)
	}

	for _, it := range t.Items {
		b.Write(cmdDoubleOn)
		label := strings.TrimSpace(it.Name)
		if q := strings.TrimSpace(it.Qty); q != "" && q != "1" {
			label = q + " x " + label
		}
		line(clip(label, Width/2)) // double-width halves the columns
		b.Write(cmdDoubleOff)
		if m := strings.TrimSpace(it.Mode); m != "" {
			line(clip("  * "+strings.ToUpper(paperText(m)), Width))
		}
		for _, m := range it.Modifiers {
			if m = strings.TrimSpace(m); m != "" {
				line(clip("  - "+m, Width))
			}
		}
		if strings.TrimSpace(it.Note) != "" {
			noteBox(&b, enc, "", it.Note)
		}
	}
	line(strings.Repeat("-", Width))

	b.Write(cmdFeedCut)
	return b.Bytes()
}

// noteBox prints a customer note in a box the kitchen cannot miss: a rule of
// '+' and '-' above and below, an optional bold label, and the text word
// wrapped inside "| " rows (newlines and tabs in the note become row breaks
// and spaces). No right border: its column would depend on how the printer
// shapes RTL or wide text. Control runes never reach the printer
// (encodeText -> paperText).
func noteBox(b *bytes.Buffer, enc func(string) []byte, label, text string) {
	line := func(s string) {
		b.Write(enc(s))
		b.WriteByte('\n')
	}
	rule := "+" + strings.Repeat("-", Width-2) + "+"
	line(rule)
	if l := strings.TrimSpace(label); l != "" {
		// Bold off before the newline, so every row starts with its text.
		b.Write(cmdBoldOn)
		b.Write(enc(clip("| "+l, Width)))
		b.Write(cmdBoldOff)
		b.WriteByte('\n')
	}
	for _, para := range strings.Split(strings.ReplaceAll(text, "\t", " "), "\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		for _, row := range wrapWords(para, Width-2) {
			line("| " + row)
		}
	}
	line(rule)
}

// ChannelTicketLabels are the pre-translated words of a delivery ticket.
// Via is the full "via <aggregator>" text (the caller fills the placeholder).
type ChannelTicketLabels struct {
	Order, Delivery, Collection, Via, NoteBox string
}

// ChannelTicketModifier is one chosen option of a delivery line.
type ChannelTicketModifier struct {
	Qty  int64
	Name string
}

// ChannelTicketLine is one line of a delivery order as the kitchen reads it.
type ChannelTicketLine struct {
	Qty       int64
	Name      string
	Modifiers []ChannelTicketModifier
	Note      string
}

// ChannelTicketOrder is the neutral input of KitchenTicketFromChannelOrder:
// what a cook needs from a delivery or collection order and nothing else (no
// prices, fees, tip or customer data exist on it). Service is "delivery" or
// "collection"; Platform is the origin slug, else the aggregator slug, else the
// translated generic label (deliveryPlatformLabel), never a plugin key, and Aggregator the relaying aggregator's slug
// ("" for a direct adapter). Time is pre-formatted (scheduled start, else
// when the order was placed). Note is the order note, "" once erased.
type ChannelTicketOrder struct {
	Service    string
	Platform   string
	Aggregator string
	OrderNo    string
	Time       string
	Note       string
	Lines      []ChannelTicketLine
}

// KitchenTicketFromChannelOrder builds the kitchen ticket of a delivery order
// (ADR-0215 Decision 3, ut-docs#6988 T2): station header, order number, the
// service as the order-type line, the platform (+ "via <aggregator>"), the
// time, the order note boxed above the items, each item with its modifiers
// and its own boxed note. Pure and byte-testable; RenderKitchenTicket prints
// it.
func KitchenTicketFromChannelOrder(station string, o ChannelTicketOrder, l ChannelTicketLabels, charset string) KitchenTicket {
	service := l.Delivery
	if o.Service == "collection" {
		service = l.Collection
	}
	source := strings.ToUpper(strings.TrimSpace(o.Platform))
	if a := strings.TrimSpace(o.Aggregator); a != "" && !strings.EqualFold(a, o.Platform) && strings.TrimSpace(l.Via) != "" {
		source = strings.TrimSpace(source + " " + l.Via)
	}
	items := make([]KitchenItem, 0, len(o.Lines))
	for _, ln := range o.Lines {
		var mods []string
		for _, m := range ln.Modifiers {
			name := strings.TrimSpace(m.Name)
			if name == "" {
				continue
			}
			if m.Qty > 1 {
				name = strconv.FormatInt(m.Qty, 10) + " x " + name
			}
			mods = append(mods, name)
		}
		items = append(items, KitchenItem{Qty: strconv.FormatInt(ln.Qty, 10), Name: ln.Name, Modifiers: mods, Note: ln.Note})
	}
	return KitchenTicket{
		Station: station, OrderNo: o.OrderNo, OrderLabel: l.Order, OrderType: service, Source: source,
		Timestamp: o.Time, Items: items, Charset: charset, Note: o.Note, NoteLabel: l.NoteBox,
	}
}
