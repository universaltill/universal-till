package noticeread_test

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/noticeread"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// The leaf package repeats the version ids; this pins them to the owners.
func TestVersionsMatchTheirOwners(t *testing.T) {
	if noticeread.CheckinVersion != enroll.NoticeVersion {
		t.Errorf("CheckinVersion %q != enroll.NoticeVersion %q", noticeread.CheckinVersion, enroll.NoticeVersion)
	}
	if noticeread.DetailsVersion != shopdetails.NoticeVersion {
		t.Errorf("DetailsVersion %q != shopdetails.NoticeVersion %q", noticeread.DetailsVersion, shopdetails.NoticeVersion)
	}
}

var banned = regexp.MustCompile(`(?i)agree|accept|consent|terms`)

// Legal s.4.1: the button is a statement of fact. No new string, route, audit
// action or API field says agree / accept / consent / terms.
func TestNoBannedWords(t *testing.T) {
	raw, err := os.ReadFile("../../web/locales/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var en map[string]string
	if err := json.Unmarshal(raw, &en); err != nil {
		t.Fatal(err)
	}
	n := 0
	for k, v := range en {
		if strings.HasPrefix(k, "notice.read.") || strings.HasPrefix(k, "registration.notice.v4.") || k == "elevation.summary.notice_read" {
			n++
			if banned.MatchString(v) || banned.MatchString(k) {
				t.Errorf("%s uses a banned word: %q", k, v)
			}
		}
	}
	if n < 28 {
		t.Errorf("found only %d notice-read strings", n)
	}
	for _, s := range []string{noticeread.PathPage, noticeread.PathConfirm, noticeread.PathLater, noticeread.PathSharing, noticeread.PathBanner,
		noticeread.AuditRead, noticeread.AuditPostponed, noticeread.CheckinField} {
		if banned.MatchString(s) {
			t.Errorf("%q uses a banned word", s)
		}
	}
	for _, k := range noticeread.AllKeys() {
		if banned.MatchString(k) {
			t.Errorf("key %q uses a banned word", k)
		}
	}
}

// The route literals in internal/pages (the demo classification needs string
// literals) must equal the constants.
func TestRouteConstants(t *testing.T) {
	src, err := os.ReadFile("../pages/notice_read.go")
	if err != nil {
		t.Fatal(err)
	}
	for method, path := range map[string]string{"GET": noticeread.PathPage, "POST": noticeread.PathConfirm} {
		if !strings.Contains(string(src), `"`+method+` `+path+`"`) {
			t.Errorf("pages/notice_read.go does not register %s %s", method, path)
		}
	}
	for _, p := range []string{"POST " + noticeread.PathLater, "POST " + noticeread.PathSharing, "GET " + noticeread.PathBanner} {
		if !strings.Contains(string(src), `"`+p+`"`) {
			t.Errorf("pages/notice_read.go does not register %s", p)
		}
	}
}
