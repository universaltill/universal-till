package cloudsync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ADR-0234 section 5 (ut-docs#7374): the check-in answer carries the main the
// cloud vouches for; a till reads it, and an unusable block is no designation.
func TestCheckinReadsVouchedMainTill(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantID  string
		wantAdr string
		wantOK  bool
	}{
		{"full block", `{"data":{"link_version":9,"main_till":{"device_id":"dev-b","lan_address":"192.168.1.20:8080"}}}`, "dev-b", "192.168.1.20:8080", true},
		{"no address yet", `{"data":{"link_version":9,"main_till":{"device_id":"dev-b"}}}`, "dev-b", "", true},
		{"old cloud sends none", `{"data":{"link_version":9}}`, "", "", false},
		{"hostname address makes the block unusable", `{"data":{"link_version":9,"main_till":{"device_id":"dev-b","lan_address":"printer.local:80"}}}`, "", "", false},
		{"blank id", `{"data":{"link_version":9,"main_till":{"device_id":" "}}}`, "", "", false},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(tc.body))
		}))
		res, err := getCheckinFull(context.Background(), srv.URL, "store-1", "tok-1", false, 0, nil)
		srv.Close()
		if err != nil || res.Status != http.StatusOK || res.LinkVersion != 9 {
			t.Fatalf("%s: res=%+v err=%v", tc.name, res, err)
		}
		if (res.Designation != nil) != tc.wantOK {
			t.Fatalf("%s: designation=%+v, want present=%v", tc.name, res.Designation, tc.wantOK)
		}
		if tc.wantOK && (res.Designation.MainDeviceID != tc.wantID || res.Designation.LANAddress != tc.wantAdr || res.Designation.LinkVersion != 9) {
			t.Fatalf("%s: designation=%+v", tc.name, res.Designation)
		}
	}
}
