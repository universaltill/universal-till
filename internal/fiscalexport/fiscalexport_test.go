package fiscalexport

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/dayrecords"
)

type file struct{ name, body string }

func zipOf(t *testing.T, files ...file) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(f.body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func tarOf(t *testing.T, files ...file) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o600, Size: int64(len(f.body))}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(f.body))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func entry(at int64, body string) file {
	return file{fmt.Sprintf("Unixt_%d_Sig-1_Log-Tra_No-1_Finish_Client-x.log", at), body}
}

func TestClosings(t *testing.T) {
	z := zipOf(t, file{"2027-01-15_00001/cashpointclosing.csv", "a"}, file{"2027-01-15_00001/transactions.csv", "b"},
		file{"2027-01-15_00002/cashpointclosing.csv", "c"}, file{"other/readme.txt", "d"})
	got, err := Closings(bytes.NewReader(z), int64(len(z)))
	if err != nil || !reflect.DeepEqual(got, []string{"2027-01-15_00001", "2027-01-15_00002"}) {
		t.Fatalf("closings = %v, %v", got, err)
	}
	damaged := bytes.Clone(z)
	damaged[len("2027-01-15_00001/cashpointclosing.csv")+30] ^= 0xff // the first file's first byte
	none := zipOf(t, file{"x/readme.txt", "d"})
	for name, b := range map[string][]byte{"empty answer": nil, "not a zip": []byte("<html>"), "cut": z[:len(z)-30], "damaged": damaged, "no closing": none} {
		if got, err := Closings(bytes.NewReader(b), int64(len(b))); err == nil {
			t.Errorf("%s: accepted, %v", name, got)
		}
	}
}

func TestScanLog(t *testing.T) {
	b := tarOf(t, file{"info.csv", "i"}, entry(300, "c"), entry(100, "a"), file{"ab_X509.pem", "p"}, entry(200, "b"))
	got, err := ScanLog(bytes.NewReader(b))
	if err != nil || got != (Log{Entries: 3, Oldest: 100, Newest: 300}) {
		t.Fatalf("log = %+v, %v", got, err)
	}
	for name, b := range map[string][]byte{"empty answer": nil, "not a tar": []byte(strings.Repeat("<html>", 200)), "cut": b[:1200], "no entries": tarOf(t, file{"info.csv", "i"}),
		"no end mark": b[:len(b)-1024]} {
		if got, err := ScanLog(bytes.NewReader(b)); err == nil {
			t.Errorf("%s: accepted, %+v", name, got)
		}
	}
}

// New entries go in unchanged; the certificates and every name we do not
// understand always go along, so nothing is lost in silence.
func TestNewEntries(t *testing.T) {
	b := tarOf(t, file{"info.csv", "i"}, entry(100, "a"), entry(200, "b"), entry(300, "c"), file{"ab_X509.pem", "p"}, file{"Gent_x.log", "g"})
	var out bytes.Buffer
	n, err := NewEntries(&out, bytes.NewReader(b), 200)
	if err != nil || n != 2 {
		t.Fatalf("%d new, %v", n, err)
	}
	var got []file
	tr := tar.NewReader(&out)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		got = append(got, file{h.Name, string(body)})
	}
	want := []file{{"info.csv", "i"}, entry(200, "b"), entry(300, "c"), {"ab_X509.pem", "p"}, {"Gent_x.log", "g"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func packed(t *testing.T, body []byte) []dayrecords.Package {
	t.Helper()
	var out []dayrecords.Package
	err := Pack(Info{StoreID: "store-1", Day: "2027-01-15", Kind: KindDevice, Content: ContentWhole, Name: "device-log.tar", ClosingRef: "day-1", LogOldest: 100, LogLast: 300},
		bytes.NewReader(body), int64(len(body)), func(p dayrecords.Package) error { out = append(out, p); return nil })
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func open(t *testing.T, z []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		out[f.Name], _ = io.ReadAll(r)
		r.Close()
	}
	return out
}

func TestPackOneFile(t *testing.T) {
	ps := packed(t, []byte("the file"))
	if len(ps) != 1 || !strings.HasPrefix(ps[0].Period, "2027-01-15T-") || ps[0].Period[12:] != ps[0].SHA256[:16] {
		t.Fatalf("packages = %d", len(ps))
	}
	f := open(t, ps[0].ZIP)
	if string(f["device-log.tar"]) != "the file" || len(f["README.txt"]) == 0 {
		t.Fatalf("files = %v", f)
	}
	var m map[string]any
	if err := json.Unmarshal(f["manifest.json"], &m); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]any{"kind": "device_export", "content": "whole_device_log", "store_id": "store-1", "day": "2027-01-15",
		"closing_ref": "day-1", "file": "device-log.tar", "file_size": 8.0, "part": 1.0, "parts": 1.0, "oldest_entry": "1970-01-01T00:01:40Z", "newest_entry": "1970-01-01T00:05:00Z"} {
		if m[k] != want {
			t.Errorf("manifest %s = %v, want %v", k, m[k], want)
		}
	}
	if again := packed(t, []byte("the file")); !bytes.Equal(again[0].ZIP, ps[0].ZIP) {
		t.Error("the same file gave other bytes")
	}
}

// A file too large for one upload is cut; the parts put together are the
// identical file, and every part fits the cloud's limit even when it cannot
// be compressed.
func TestPackCutsALargeFile(t *testing.T) {
	body := make([]byte, 2*partSize+7)
	rand.New(rand.NewSource(1)).Read(body)
	ps := packed(t, body)
	if len(ps) != 3 {
		t.Fatalf("%d parts", len(ps))
	}
	var joined []byte
	for i, p := range ps {
		f := open(t, p.ZIP)
		joined = append(joined, f[fmt.Sprintf("device-log.tar.part-%03d-of-003", i+1)]...)
		if c, err := p.Content(); err != nil || len(c) > 7_500_000 {
			t.Errorf("part %d is %d bytes, %v", i+1, len(c), err)
		}
	}
	if !bytes.Equal(joined, body) {
		t.Error("the parts do not give the file back")
	}
}
