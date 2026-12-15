package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
)

// ut-docs#5923: a sales-copy page fetched before a promote and applied after
// it must be refused in its own transaction (ErrNotReplica), writing nothing.

// snapshotCopy dumps every mirror_* table (state included) as sorted strings.
func snapshotCopy(t *testing.T, db *sql.DB) string {
	t.Helper()
	var out []string
	for _, tb := range []string{"mirror_sales", "mirror_sale_lines", "mirror_sale_line_modifiers", "mirror_payments",
		"mirror_sale_charges", "mirror_sale_discounts", "mirror_sale_links", "mirror_closes",
		"mirror_sale_arrivals", "mirror_state"} {
		rows, err := db.Query(`SELECT * FROM ` + tb)
		if err != nil {
			t.Fatalf("snapshot %s: %v", tb, err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprintf("%s %v", tb, vals))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// sale5923 is testMirrorSale dated today (no fixed dates).
func sale5923(id, origin string, total int64) *MirrorSale {
	s := testMirrorSale(id, origin, total)
	now := time.Now().UTC()
	s.CreatedAt, s.LocalDate = now.Format(time.RFC3339), now.Local().Format("2006-01-02")
	return s
}

func promoteFor5923(t *testing.T, sqlDB *sql.DB, blankWith *string) {
	t.Helper()
	ctx := context.Background()
	s := NewSettingsRepo(sqlDB)
	if blankWith != nil {
		if err := s.Set(ctx, "sync.primary_url", *blankWith); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := s.ClearReplicaIdentity(ctx); err != nil {
		t.Fatalf("promote: %v", err)
	}
}

func replicaCopy5923(t *testing.T) (*sql.DB, *SalesMirrorRepo) {
	t.Helper()
	sqlDB := openMirrorRepoDB(t)
	if err := NewSettingsRepo(sqlDB).Set(context.Background(), "sync.primary_url", "https://main.test"); err != nil {
		t.Fatal(err)
	}
	return sqlDB, NewSalesMirrorRepo(sqlDB)
}

func TestApplyFeedPage_RefusedAfterPromote_5923(t *testing.T) {
	for _, mode := range []string{"cleared", "whitespace"} {
		t.Run(mode, func(t *testing.T) {
			sqlDB, r := replicaCopy5923(t)
			ctx := context.Background()
			startCopy(t, r, "e1", 0)
			o := MirrorApplyOpts{SelfTillID: "tillB", Now: time.Now()}
			if _, err := r.ApplyFeedPage(ctx, MirrorFeedPage{Epoch: "e1", MainTillID: "main", FromSeq: 0, ToSeq: 1,
				Records: []MirrorRecord{saleRec(1, sale5923("A", "main", 100))}}, o); err != nil {
				t.Fatal(err)
			}
			if mode == "whitespace" {
				ws := "   "
				promoteFor5923(t, sqlDB, &ws)
			} else {
				promoteFor5923(t, sqlDB, nil)
			}
			before := snapshotCopy(t, sqlDB)

			voided := sale5923("A", "main", 100)
			voided.Status = "voided"
			z := int64(7)
			page := MirrorFeedPage{Epoch: "e1", MainTillID: "other-main", FromSeq: 1, ToSeq: 5, Horizon: 9, Records: []MirrorRecord{
				saleRec(2, sale5923("X", "main", 50)),
				saleRec(3, voided),
				{Seq: 4, Op: MirrorOpClose, Close: &MirrorClose{ID: "c1", OriginTillID: "main", Kind: "eod", Period: "day",
					ZNumber: &z, ContentJSON: "{}", CreatedAt: time.Now().UTC().Format(time.RFC3339)}},
				saleRec(5, sale5923("OWN", "tillB", 70)),
			}}
			_, err := r.ApplyFeedPage(ctx, page, o)
			if !errors.Is(err, ErrNotReplica) {
				t.Fatalf("err = %v, want ErrNotReplica", err)
			}
			if after := snapshotCopy(t, sqlDB); after != before {
				t.Fatalf("copy changed:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

func TestApplyStatePage_RefusedAfterPromote_5923(t *testing.T) {
	t.Run("first page", func(t *testing.T) {
		sqlDB, r := replicaCopy5923(t)
		startCopy(t, r, "e1", 3)
		promoteFor5923(t, sqlDB, nil)
		before := snapshotCopy(t, sqlDB)
		_, err := r.ApplyStatePage(context.Background(), "", MirrorStatePage{Epoch: "e2", MainTillID: "main", ResumeSeq: 8, More: true,
			NextCursor: "n1", Records: []MirrorRecord{saleRec(8, sale5923("X", "main", 50))}},
			MirrorApplyOpts{SelfTillID: "tillB", Now: time.Now()})
		if !errors.Is(err, ErrNotReplica) {
			t.Fatalf("err = %v, want ErrNotReplica", err)
		}
		if after := snapshotCopy(t, sqlDB); after != before {
			t.Fatalf("copy changed:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
	t.Run("continuing page", func(t *testing.T) {
		sqlDB, r := replicaCopy5923(t)
		ctx := context.Background()
		o := MirrorApplyOpts{SelfTillID: "tillB", Now: time.Now()}
		startCopy(t, r, "e1", 3)
		if err := r.StartResync(ctx, "e2"); err != nil {
			t.Fatal(err)
		}
		if _, err := r.ApplyStatePage(ctx, "", MirrorStatePage{Epoch: "e2", MainTillID: "main", ResumeSeq: 8, More: true,
			NextCursor: "n1", Records: []MirrorRecord{saleRec(8, sale5923("A", "main", 10))}}, o); err != nil {
			t.Fatal(err)
		}
		promoteFor5923(t, sqlDB, nil)
		before := snapshotCopy(t, sqlDB)
		_, err := r.ApplyStatePage(ctx, "n1", MirrorStatePage{Epoch: "e2", MainTillID: "main", ResumeSeq: 8, More: false,
			Records: []MirrorRecord{saleRec(8, sale5923("X", "main", 50))}}, o)
		if !errors.Is(err, ErrNotReplica) {
			t.Fatalf("err = %v, want ErrNotReplica", err)
		}
		if after := snapshotCopy(t, sqlDB); after != before {
			t.Fatalf("copy changed:\nbefore:\n%s\nafter:\n%s", before, after)
		}
	})
}
