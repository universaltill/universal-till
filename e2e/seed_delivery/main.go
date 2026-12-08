// Command seed_delivery puts delivery orders on a throwaway e2e till for
// delivery-board-geometry-6988.spec.ts (ut-docs#6988 Tester D1): new orders
// with a long note, an unbreakable platform slug, one with no platform slug
// (the generic "Delivery platform" label) and one with only an aggregator
// ("deliverect"), plus an accepted one (ut-docs#7486). Run
// after seed_demo (the lines map to demo item itm001). Generic test data only.
//
// It also marks the till as checked in now, so the board is not in its
// "offline" state (run-till-delivery.sh gives the till dummy cloud
// credentials pointed at a closed port, so the Accept buttons render).
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/money"
)

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(2)
}

func main() {
	dataDir := os.Getenv("UT_DATA_DIR")
	if dataDir == "" {
		fatalf("UT_DATA_DIR must be set")
	}
	conn, err := db.Open(filepath.Join(dataDir, "unitill-pos.db"))
	if err != nil {
		fatalf("open db: %v", err)
	}
	defer conn.Close()
	ctx := context.Background()
	now := time.Now().UTC()
	repo := data.NewChannelOrdersRepo(conn.DB)
	orders := []struct {
		ext, status, origin, note, aggregator string
	}{
		{"E2E-D101", "new", "", "Please ring the bell twice. " + strings.Repeat("No sesame at all. ", 6), ""},
		{"E2E-D102", "new", "averyveryverylongplatformslugwithoutanybreakpoint", "", ""},
		{"E2E-D103", "new", "demo", "Extra napkins", ""},
		{"E2E-D104", "accepted", "demo", "", ""},
		{"E2E-D105", "new", "", "", "deliverect"},
	}
	for i, o := range orders {
		in := data.ChannelOrderInput{
			DirectiveID: "dir-" + o.ext, ConnectionID: "e2e-conn", PluginKey: "com.universaltill.channel-demo-delivery",
			ExternalOrderID: o.ext, Revision: 1, OrderNumber: "#" + o.ext, PlacedAt: now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339),
			Currency: "GBP", Status: o.status, Total: money.FromMinor(1250), LocationID: "loc_main",
			Lines: []data.ChannelOrderLineInput{{LineID: "l1", CloudItemID: "itm001", Name: "Test item", Qty: 2,
				UnitPrice: money.FromMinor(625), TaxBP: 2000, TaxIncluded: true}},
			Note: o.note,
			Delivery: &data.ChannelDeliveryInput{Service: "delivery", AcceptBy: now.Add(2*time.Hour + time.Duration(i)*time.Minute).Format(time.RFC3339),
				PrepMinutes: 20, OriginChannel: o.origin, Aggregator: o.aggregator},
		}
		if _, err := repo.Apply(ctx, in); err != nil {
			fatalf("seed delivery order %s: %v", o.ext, err)
		}
	}
	if err := data.NewSettingsRepo(conn.DB).Set(ctx, enroll.KeyLastCheckinAt, now.Format(time.RFC3339)); err != nil {
		fatalf("mark checked in: %v", err)
	}
	fmt.Printf("Seeded %d delivery orders for e2e\n", len(orders))
}
