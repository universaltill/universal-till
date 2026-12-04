package catsync

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7870: "tags" is an additive ADR-0051 row field. A row adds tags
// and never removes one; an absent field leaves the item's tags alone.

func tagsOf(t *testing.T, sqlDB *sql.DB, ext string) []string {
	t.Helper()
	tags, err := data.NewCatalogRepo(sqlDB).ItemTags(context.Background(), sqlDB, linkedItem(t, sqlDB, ext))
	if err != nil {
		t.Fatalf("ItemTags(%s): %v", ext, err)
	}
	return tags
}

const hatWithTags = `{"external_id":"h-1","name":"Sun hat","price_minor":999,"tags":["Summer"," gifts "]}`

func TestRun_CreateCarriesTags(t *testing.T) {
	sqlDB := openDB(t)
	wantCounts(t, run(t, sqlDB, true, hatWithTags), 1, 0, 0, 0)
	if got, want := tagsOf(t, sqlDB, "h-1"), []string{"Summer", "gifts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	// The same row again changes nothing.
	wantCounts(t, run(t, sqlDB, true, hatWithTags), 0, 0, 1, 0)
}

func TestRun_TagsAreAddedNeverRemoved(t *testing.T) {
	sqlDB := openDB(t)
	run(t, sqlDB, true, hatWithTags)
	other := `{"external_id":"h-1","name":"Sun hat","price_minor":999,"tags":["SUMMER","Beach"]}`

	// A preview reports the change and writes nothing.
	res := run(t, sqlDB, false, other)
	wantCounts(t, res, 0, 1, 0, 0)
	if got := strings.Join(res.Samples[0].Changes, ","); got != "tags" {
		t.Fatalf("preview changes = %q, want %q", got, "tags")
	}
	if got, want := tagsOf(t, sqlDB, "h-1"), []string{"Summer", "gifts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("a preview wrote tags: %v, want %v", got, want)
	}

	wantCounts(t, run(t, sqlDB, true, other), 0, 1, 0, 0)
	// "SUMMER" is the tag the item has (its spelling stays), "gifts" is not
	// in the row and stays, "Beach" is new.
	if got, want := tagsOf(t, sqlDB, "h-1"), []string{"Summer", "gifts", "Beach"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
}

func TestImportWithoutTagsColumnKeepsTags(t *testing.T) {
	want := []string{"Summer", "gifts"}
	for name, body := range map[string]string{
		"absent": `{"external_id":"h-1","name":"Sun hat","price_minor":999}`,
		"null":   `{"external_id":"h-1","name":"Sun hat","price_minor":999,"tags":null}`,
		"empty":  `{"external_id":"h-1","name":"Sun hat","price_minor":999,"tags":[]}`,
		"blank":  `{"external_id":"h-1","name":"Sun hat","price_minor":999,"tags":["  "]}`,
	} {
		t.Run(name, func(t *testing.T) {
			sqlDB := openDB(t)
			run(t, sqlDB, true, hatWithTags)
			wantCounts(t, run(t, sqlDB, true, body), 0, 0, 1, 0)
			if got := tagsOf(t, sqlDB, "h-1"); !reflect.DeepEqual(got, want) {
				t.Fatalf("tags = %v, want %v (a row never clears tags)", got, want)
			}
		})
	}
}

func TestImportRowBadTagIsRowIssueNotBatchFailure(t *testing.T) {
	sqlDB := openDB(t)
	res := run(t, sqlDB, true,
		`{"external_id":"a","name":"Sun hat","price_minor":999,"tags":["Summer","ut:forged"]}`,
		`{"external_id":"b","name":"Mug","price_minor":450,"tags":["Kitchen"]}`,
	)
	wantCounts(t, res, 1, 0, 0, 1)
	bad := res.Samples[0]
	if bad.IssueCode != IssueTagInvalid || len(bad.IssueArgs) != 1 || bad.IssueArgs[0] != "ut:forged" {
		t.Fatalf("row 1 issue = %q %v, want %q [ut:forged]", bad.IssueCode, bad.IssueArgs, IssueTagInvalid)
	}
	if got, want := tagsOf(t, sqlDB, "b"), []string{"Kitchen"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("row 2 tags = %v, want %v (the good row still lands)", got, want)
	}
}

func TestParseRow_TooManyTags(t *testing.T) {
	labels := make([]string, 0, 21)
	for i := 0; i < 21; i++ {
		labels = append(labels, `"tag `+string(rune('a'+i))+`"`)
	}
	_, _, is := parseRow([]byte(`{"external_id":"a","name":"Sun hat","price_minor":999,"tags":[` + strings.Join(labels, ",") + `]}`))
	if is.Code != IssueTooManyTags || len(is.Args) != 1 || is.Args[0] != "20" {
		t.Fatalf("issue = %q %v, want %q [20]", is.Code, is.Args, IssueTooManyTags)
	}
}

// A refused label is shown to the operator in the row issue; what made it
// refused (a line break, a bidi override) must not travel with it.
func TestParseRow_BadTagIssueLabelIsSafeToShow(t *testing.T) {
	_, _, is := parseRow([]byte(`{"external_id":"a","name":"Sun hat","price_minor":999,"tags":["a\u202eb\nc"]}`))
	if is.Code != IssueTagInvalid || len(is.Args) != 1 || is.Args[0] != "a?b?c" {
		t.Fatalf("issue = %q %q, want %q [a?b?c]", is.Code, is.Args, IssueTagInvalid)
	}
	long := strings.Repeat("x", 60)
	_, _, is = parseRow([]byte(`{"external_id":"a","name":"Sun hat","price_minor":999,"tags":["` + long + `"]}`))
	if want := strings.Repeat("x", 40) + "..."; is.Code != IssueTagInvalid || is.Args[0] != want {
		t.Fatalf("issue = %q %q, want the label clipped to %q", is.Code, is.Args, want)
	}
}

// An item already at its 20 tags takes no more: the row is unchanged, not
// a failure, and a re-run settles.
func TestRun_TagsItemAtLimitIsUnchanged(t *testing.T) {
	sqlDB := openDB(t)
	labels := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		labels = append(labels, `"tag `+string(rune('a'+i))+`"`)
	}
	run(t, sqlDB, true, `{"external_id":"h-1","name":"Sun hat","price_minor":999,"tags":[`+strings.Join(labels, ",")+`]}`)
	if got := len(tagsOf(t, sqlDB, "h-1")); got != 20 {
		t.Fatalf("tags = %d, want 20", got)
	}
	wantCounts(t, run(t, sqlDB, true, `{"external_id":"h-1","name":"Sun hat","price_minor":999,"tags":["One more"]}`), 0, 0, 1, 0)
	if got := len(tagsOf(t, sqlDB, "h-1")); got != 20 {
		t.Fatalf("tags = %d after a 21st, want 20", got)
	}
}
