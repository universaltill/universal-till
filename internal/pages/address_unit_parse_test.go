package pages

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// The unit (flat) parser lives in the shared address JS; this runs it under
// node (skipped where node is absent) against the cases the owner reported.
func TestAddressUnit_FlatTypedButNotInTheFinderRow(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	script := `global.window = {}; const L = require(require("path").resolve(process.argv[2]));
const street = {line1: '180 Station Road', city: 'London', postcode: 'N3 2SG'};
const out = {
 flat: L.placeUnit(street, 'Flat 1, 180 Station Road, N32Sg'),
 apt: L.placeUnit({number: '12', street: 'High St'}, 'Apartment 3B 12 High St'),
 unit: L.placeUnit({line1: 'Dock Road'}, 'Unit 4, Dock Road'),
 noUnit: L.placeUnit(street, '180 Station Road'),
 rowHas: L.placeUnit({line1: 'Flat 1', line2: '180 Station Road'}, 'Flat 1, 180 Station Road'),
 rowHasInLine: L.placeUnit({line: 'Flat 1 180 Station Road, London'}, 'flat 1 180 station road'),
 streetNumberOnly: L.parseUnit('180 Station Road'),
 slash: L.parseUnit('Flat 1/2, 5 Elm Way'), letter: L.parseUnit('flat a 7 Elm Way'), hash: L.parseUnit('#4 Elm Way'),
 bare: L.parseUnit('1, 180 Station Road'), bareOne: L.parseUnit('1, Station Road'), ground: L.parseUnit('Ground floor, 9 Elm Way'),
 onlyFlat: L.parseUnit('Flat 1'), buildingLine: L.placeUnit({line1: '180 Station Road', line2: 'Park House'}, 'Flat 2, 180 Station Road'),
 house1: L.splitHouse('Flat 1, 180'), house2: L.splitHouse('Flat 1 180'), house3: L.splitHouse('180'),
};
console.log(JSON.stringify(out));`
	f := t.TempDir() + "/t.js"
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	_, thisFile, _, _ := runtime.Caller(0)
	js := filepath.Join(filepath.Dir(thisFile), "..", "..", "web", "public", "address-list.js")
	b, err := exec.Command(node, f, js).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, b)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	want := map[string]string{
		"flat":             `{"line1":"Flat 1","line2":"180 Station Road","line3":"","line4":""}`,
		"apt":              `{"line1":"Apartment 3B","line2":"12 High St","line3":"","line4":""}`,
		"unit":             `{"line1":"Unit 4","line2":"Dock Road","line3":"","line4":""}`,
		"noUnit":           `null`,
		"rowHas":           `null`,
		"rowHasInLine":     `null`,
		"streetNumberOnly": `null`,
		"slash":            `{"unit":"Flat 1/2","rest":"5 Elm Way"}`,
		"letter":           `{"unit":"Flat A","rest":"7 Elm Way"}`,
		"hash":             `{"unit":"#4","rest":"Elm Way"}`,
		"bare":             `{"unit":"1","rest":"180 Station Road"}`,
		"bareOne":          `null`,
		"ground":           `{"unit":"Ground floor","rest":"9 Elm Way"}`,
		"onlyFlat":         `null`,
		"buildingLine":     `{"line1":"Flat 2","line2":"180 Station Road","line3":"Park House","line4":""}`,
		"house1":           `{"unit":"Flat 1","number":"180"}`,
		"house2":           `{"unit":"Flat 1","number":"180"}`,
		"house3":           `null`,
	}
	for k, w := range want {
		if string(got[k]) != w {
			t.Errorf("%s = %s, want %s", k, got[k], w)
		}
	}
}
