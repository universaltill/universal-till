package dayrecords_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"io"
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/dayrecords"
)

func sample(total string) data.DayRecords {
	return data.DayRecords{Day: "2027-01-15", Sales: 1, Tables: []data.DayRecordTable{
		{Name: "sales", Columns: []string{"id", "total", "text"}, Rows: [][]string{{"s1", total, "a, \"b\"\nc"}}},
		{Name: "shifts", Columns: []string{"id"}},
	}}
}

func files(t *testing.T, z []byte) map[string][]byte {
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

func TestBuild(t *testing.T) {
	p, err := dayrecords.Build("store-1", sample("1000"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(p.ZIP)
	h := hex.EncodeToString(sum[:])
	if p.SHA256 != h || p.Period != "2027-01-15T-"+h[:16] || p.Day != "2027-01-15" || p.Sales != 1 {
		t.Fatalf("package = %s %s %s %d", p.Period, p.SHA256, p.Day, p.Sales)
	}
	f := files(t, p.ZIP)
	rows, err := csv.NewReader(bytes.NewReader(f["sales.csv"])).ReadAll()
	if err != nil || !reflect.DeepEqual(rows, [][]string{{"id", "total", "text"}, {"s1", "1000", "a, \"b\"\nc"}}) {
		t.Fatalf("sales.csv = %v %v", rows, err)
	}
	if string(f["shifts.csv"]) != "id\n" {
		t.Errorf("an empty table keeps its header, got %q", f["shifts.csv"])
	}
	if len(f["README.txt"]) == 0 {
		t.Error("no README.txt")
	}
	var m struct {
		Day     string `json:"day"`
		StoreID string `json:"store_id"`
		Files   []struct {
			Name   string `json:"name"`
			Rows   int    `json:"rows"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
	}
	if err := json.Unmarshal(f["manifest.json"], &m); err != nil {
		t.Fatal(err)
	}
	if m.Day != "2027-01-15" || m.StoreID != "store-1" || len(m.Files) != 2 {
		t.Fatalf("manifest = %+v", m)
	}
	for _, x := range m.Files {
		s := sha256.Sum256(f[x.Name])
		if x.SHA256 != hex.EncodeToString(s[:]) {
			t.Errorf("%s: wrong checksum", x.Name)
		}
	}
	if m.Files[0].Rows != 1 || m.Files[1].Rows != 0 {
		t.Errorf("row counts = %+v", m.Files)
	}
	same, _ := dayrecords.Build("store-1", sample("1000"))
	if !bytes.Equal(same.ZIP, p.ZIP) {
		t.Error("the same records gave other bytes")
	}
	if other, _ := dayrecords.Build("store-1", sample("999")); other.Period == p.Period {
		t.Error("changed records kept the same key")
	}
}

func TestContentIsWhatTheCloudChecks(t *testing.T) {
	p, err := dayrecords.Build("store-1", sample("1000"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Content()
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Format string `json:"format"`
		SHA256 string `json:"sha256"`
		ZIP    string `json:"zip_base64"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	z, err := base64.StdEncoding.DecodeString(c.ZIP)
	if err != nil || c.Format != "zip" || c.SHA256 != p.SHA256 || !bytes.Equal(z, p.ZIP) {
		t.Fatalf("content = %s %s %v", c.Format, c.SHA256, err)
	}
}
