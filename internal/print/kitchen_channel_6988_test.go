package print

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// ut-docs#6988 T2 (#6991): the kitchen ticket of a delivery order. Pure: the
// caller translates labels and formats the time; no prices, ever.

var updateGolden = flag.Bool("update-kitchen-golden", false, "rewrite testdata/kitchen_channel_*.escpos")

func channelLabels() ChannelTicketLabels {
	return ChannelTicketLabels{Order: "ORDER", Delivery: "Delivery", Collection: "Collection", Via: "via deliverect", NoteBox: "NOTE FROM THE CUSTOMER"}
}

func channelOrder() ChannelTicketOrder {
	return ChannelTicketOrder{
		Service: "delivery", Platform: "deliveroo", Aggregator: "deliverect", OrderNo: "D-1042", Time: "2031-12-24 18:30",
		Note: "No nuts please, severe allergy",
		Lines: []ChannelTicketLine{
			{Qty: 2, Name: "Cheeseburger", Modifiers: []ChannelTicketModifier{{Qty: 1, Name: "No onions"}, {Qty: 2, Name: "Extra cheese"}}, Note: "well done"},
			{Qty: 1, Name: "Fries"},
		},
	}
}

func TestKitchenTicketFromChannelOrder_Content(t *testing.T) {
	tk := KitchenTicketFromChannelOrder("KITCHEN", channelOrder(), channelLabels(), "")
	out := RenderKitchenTicket(tk)
	s := string(out)
	for _, want := range []string{"KITCHEN", "ORDER\n", "D-1042", "DELIVERY\n", "DELIVEROO via deliverect", "2031-12-24 18:30",
		"2 x Cheeseburger", "- No onions", "- 2 x Extra cheese", "Fries", "NOTE FROM THE CUSTOMER", "| No nuts please, severe allergy", "| well done"} {
		if !strings.Contains(s, want) {
			t.Errorf("ticket lacks %q", want)
		}
	}
	// The order note box comes before the first item.
	if strings.Index(s, "No nuts please") > strings.Index(s, "Cheeseburger") {
		t.Error("the order note must print above the items")
	}
	if bytes.Contains(out, cmdKickDrawer) {
		t.Error("a kitchen ticket never opens the drawer")
	}
	if !bytes.HasSuffix(out, cmdFeedCut) {
		t.Error("no cut")
	}
	c := channelOrder()
	c.Service, c.Aggregator = "collection", ""
	if s := string(RenderKitchenTicket(KitchenTicketFromChannelOrder("", c, channelLabels(), ""))); !strings.Contains(s, "COLLECTION\n") || strings.Contains(s, "via") {
		t.Errorf("collection / direct adapter header wrong:\n%s", s)
	}
}

func TestKitchenTicketFromChannelOrder_NoNoteNoBox(t *testing.T) {
	c := channelOrder()
	c.Note, c.Lines[0].Note = "", ""
	s := string(RenderKitchenTicket(KitchenTicketFromChannelOrder("K", c, channelLabels(), "")))
	if strings.Contains(s, "NOTE FROM THE CUSTOMER") || strings.Contains(s, "+---") {
		t.Fatalf("a ticket without notes printed a box:\n%s", s)
	}
}

func TestKitchenTicketFromChannelOrder_LongNoteWrapsWithinTheBox(t *testing.T) {
	c := channelOrder()
	c.Note = strings.Repeat("allergy peanut sesame ", 20) + "line two\nthird\tline"
	out := RenderKitchenTicket(KitchenTicketFromChannelOrder("K", c, channelLabels(), ""))
	all := strings.Join(strings.Fields(strings.ReplaceAll(c.Note, "\t", " ")), " ")
	var got []string
	for _, ln := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(ln, "| ") {
			if utf8.RuneCountInString(ln) > Width {
				t.Errorf("box row wider than the paper: %q", ln)
			}
			got = append(got, strings.TrimPrefix(ln, "| "))
		}
	}
	joined := strings.Join(strings.Fields(strings.Join(got, " ")), " ")
	if !strings.Contains(joined, all) {
		t.Fatalf("note text lost in wrapping:\n got %q\nwant %q", joined, all)
	}
}

func TestKitchenTicketFromChannelOrder_RTLAndControlsSafe(t *testing.T) {
	c := channelOrder()
	c.Note = "بدون بادام زمینی، حساسیت شدید" // fa: no peanuts, severe allergy
	c.Lines[0].Name = "همبرگر"
	c.Lines[1].Note = "a\x1b@b" // an ESC sequence in free text must never reach the printer
	out := RenderKitchenTicket(KitchenTicketFromChannelOrder("K", c, channelLabels(), ""))
	if !bytes.Contains(out, []byte(c.Note)) || !bytes.Contains(out, []byte("همبرگر")) {
		t.Fatal("RTL text not printed byte for byte in utf8")
	}
	if bytes.Contains(out, []byte("a\x1b@b")) {
		t.Fatal("a control sequence from a note reached the printer")
	}
}

func TestKitchenTicketFromChannelOrder_Golden(t *testing.T) {
	cases := map[string]ChannelTicketOrder{"delivery": channelOrder()}
	rtl := channelOrder()
	rtl.Note, rtl.Lines[0].Name = "بدون بادام زمینی، حساسیت شدید "+strings.Repeat("لطفا ", 12), "همبرگر"
	cases["rtl_long_note"] = rtl
	for name, o := range cases {
		got := RenderKitchenTicket(KitchenTicketFromChannelOrder("KITCHEN", o, channelLabels(), ""))
		path := filepath.Join("testdata", "kitchen_channel_6988_"+name+".escpos")
		if *updateGolden {
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: ticket bytes changed (run with -update-kitchen-golden after checking the change)", name)
		}
	}
}

// The new fields are empty on a sale's ticket: its bytes are unchanged.
func TestRenderKitchenTicket_SaleTicketUnchangedByChannelFields(t *testing.T) {
	a := RenderKitchenTicket(sampleTicket())
	tk := sampleTicket()
	tk.Source, tk.Note, tk.NoteLabel = "", "", ""
	if !bytes.Equal(a, RenderKitchenTicket(tk)) {
		t.Fatal("empty channel fields changed a sale ticket")
	}
}
