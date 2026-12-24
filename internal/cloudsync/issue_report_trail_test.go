package cloudsync

import (
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/actiontrail"
	"github.com/universaltill/universal-till/internal/issuereport"
	"github.com/universaltill/universal-till/internal/logging"
)

func TestMergedLogLinesInterleavesOldestFirst(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second)
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	logs := []logging.Problem{ // newest first, as logging.Recent returns
		{At: at(5), Level: "ERROR", Msg: "e5"},
		{At: at(2), Level: "WARN", Msg: "w2"},
	}
	trail := []actiontrail.Entry{
		{At: at(1), Method: "GET", Route: "/a", Kind: "page", Status: 200},
		{At: at(2), Method: "POST", Route: "/b", Kind: "call", Status: 500},
		{At: at(9), Method: "GET", Route: "/c", Kind: "page", Status: 200},
	}
	got := mergedLogLines(logs, trail, nil)
	if len(got) != 5 {
		t.Fatalf("len %d: %v", len(got), got)
	}
	wantLevels := []string{"action", "WARN", "action", "ERROR", "action"}
	for i, l := range got {
		parts := strings.SplitN(l, "\t", 3)
		if len(parts) != 3 || parts[1] != wantLevels[i] {
			t.Errorf("line %d = %q, want level %s", i, l, wantLevels[i])
		}
	}
}

func TestMergedLogLinesNoTrailSameLinesOldestFirst(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second)
	logs := []logging.Problem{
		{At: base.Add(2 * time.Second), Level: "ERROR", Msg: "b"},
		{At: base, Level: "WARN", Msg: "a"},
	}
	got := mergedLogLines(logs, nil, nil)
	if len(got) != 2 || !strings.HasSuffix(got[0], "\tWARN\ta") || !strings.HasSuffix(got[1], "\tERROR\tb") {
		t.Fatalf("%v", got)
	}
}

func TestMergedLogLinesRedactsActionLines(t *testing.T) {
	e := actiontrail.Entry{At: time.Now().UTC(), Method: "GET", Route: "/x Bearer abcdefghijklmnopqrstuvwx", Kind: "page", Status: 200}
	got := mergedLogLines(nil, []actiontrail.Entry{e}, nil)
	if len(got) != 1 || strings.Contains(got[0], "abcdefghijklmnopqrstuvwx") {
		t.Fatalf("not redacted: %v", got)
	}
}

func TestMergedLogLines_RestartLineSortedByTime(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second)
	logs := []logging.Problem{
		{At: base.Add(10 * time.Second), Level: "ERROR", Msg: "late"},
		{At: base, Level: "WARN", Msg: "early"},
	}
	r := &issuereport.Restart{At: base.Add(5 * time.Second), Mechanism: "reexec", Platform: "linux"}
	got := mergedLogLines(logs, nil, r)
	if len(got) != 3 {
		t.Fatalf("%v", got)
	}
	want := r.At.Format("2006-01-02T15:04:05Z07:00") + "\trestart\tmechanism=reexec platform=linux"
	if got[1] != want {
		t.Fatalf("line 1 = %q, want %q", got[1], want)
	}
}

func TestMergedLogLines_NilRestartUnchanged(t *testing.T) {
	if got := mergedLogLines(nil, nil, nil); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

// ut-docs#8773: a bundle an older till saved holds the lines as written.
func TestMergedLogLinesMasksAnOldBundle(t *testing.T) {
	orig := issuereport.PrivateValuesLookup
	t.Cleanup(func() { issuereport.PrivateValuesLookup = orig })
	issuereport.PrivateValuesLookup = func(string) (issuereport.PrivateValues, error) {
		return issuereport.PrivateValues{Tills: []string{"Bar South"}}, nil
	}
	at := time.Date(2024, 3, 1, 10, 0, 0, 0, time.UTC)
	got := mergedLogLines([]logging.Problem{{At: at, Level: "WARN",
		Msg: `voucher overdrawn: "GS-2026-004711" balance went to -12.50 after sale R-7 from Bar South`}}, nil, nil)
	want := "2024-03-01T10:00:00Z\tWARN\tvoucher overdrawn: \"…4711\" balance went to [amount] after sale R-7 from [till]"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}
