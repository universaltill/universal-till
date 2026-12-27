package pages

import (
	"context"
	_ "embed" // shopSetupAnswered
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/discovery"
)

//go:embed testdata/shop_setup_answered.json
var shopSetupAnswered []byte

// answeredFields are fields a message gained after a released till already knew
// the message, as "<type>.<field>": an older till would silently ignore them.
var answeredFields = map[string]bool{
	// TestDeleteModifierGroup_OnlyUnused8963 (cloudsync) holds it to this.
	"delete_modifier_group.only_unused": true,
}

// testdata/shop_setup_answered.json lists the shop setup messages this till
// really applies: a type whose handler still says "is not supported on this
// till" is not in it; "report:<key>" is a report it sends. When a release is cut, its file is copied to ut-cloud
// internal/claims/testdata/till_answers/<version>.json, where a test compares
// it with the minimum till version my. promises for each message.
func TestShopSetupAnsweredListIsCurrent(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	resetPrinterSearch(t)
	resetCardReaderSearch(t)
	old := discoveryBrowsePrinters
	t.Cleanup(func() { discoveryBrowsePrinters = old })
	discoveryBrowsePrinters = func(context.Context, time.Duration) ([]discovery.PrinterCandidate, error) { return nil, nil }
	got := []string{}
	for typ, hook := range buildCloudHooks(d, func(context.Context) {}).ShopSetup {
		// An empty payload is refused by a built handler, in its own words.
		if _, err := hook(t.Context(), cloudsync.ShopSetupPayload{}); err == nil || !strings.HasSuffix(err.Error(), "is not supported on this till") {
			got = append(got, typ)
		}
	}
	d.AsyncWork.Wait()
	for key, report := range shopSetupReports {
		if report(t.Context(), d) != nil {
			got = append(got, "report:"+key)
		}
	}
	for field, takes := range answeredFields {
		if takes {
			got = append(got, field)
		}
	}
	sort.Strings(got)
	var want []string
	if err := json.Unmarshal(shopSetupAnswered, &want); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		list, _ := json.MarshalIndent(got, "", "  ")
		t.Fatalf("testdata/shop_setup_answered.json is not what this till answers; it must be:\n%s", list)
	}
}
