package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// hostFunctionsFile is the public list of what a plugin may import from the
// till, and since which release (ut-docs#8865). The marketplace and the
// plugins' CI work out from it which till a built plugin needs.
const hostFunctionsFile = "hostfunctions.json"

// The entries up to frozenThrough are in tills that shops run, so they never
// change again: a wrong "since" would offer a plugin to a till that cannot
// start it. After a release with new functions, move frozenThrough to it and
// set frozenSum to the sum the failing test prints.
const (
	frozenThrough = "0.46.1"
	frozenSum     = "2d93e702065173db"
)

type hostFunction struct {
	Since   string   `json:"since"`
	Params  []string `json:"params"`
	Results []string `json:"results"`
}

type hostFunctionList struct {
	About             string                  `json:"about"`
	OldestCountedTill string                  `json:"oldest_counted_till"`
	Functions         map[string]hostFunction `json:"functions"`
}

func readHostFunctionList(t *testing.T) hostFunctionList {
	t.Helper()
	raw, err := os.ReadFile(hostFunctionsFile)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var l hostFunctionList
	if err := dec.Decode(&l); err != nil {
		t.Fatalf("%s: %v", hostFunctionsFile, err)
	}
	return l
}

func wasmTypes(ts []api.ValueType) []string {
	out := []string{}
	for _, v := range ts {
		out = append(out, api.ValueTypeName(v))
	}
	return out
}

// Every function the till really registers is in the list with its exact
// shape, and the list names nothing the till does not have.
func TestHostFunctionListMatchesTheTill(t *testing.T) {
	l := readHostFunctionList(t)
	ctx := context.Background()
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
	defer rt.Close(ctx)
	if err := instantiateHostModule(ctx, rt); err != nil {
		t.Fatal(err)
	}
	have := rt.Module("ut").ExportedFunctionDefinitions()
	if len(have) == 0 {
		t.Fatal("the till registers no functions: this test checks nothing")
	}
	for name, def := range have {
		e, ok := l.Functions[name]
		if !ok {
			t.Errorf("%s: missing in %s. Add it with \"since\" set to the release it ships in", name, hostFunctionsFile)
			continue
		}
		if p, r := wasmTypes(def.ParamTypes()), wasmTypes(def.ResultTypes()); !slices.Equal(p, e.Params) || !slices.Equal(r, e.Results) {
			t.Errorf("%s: the till has %v -> %v, the list says %v -> %v. A plugin built for the old shape no longer starts, so a changed shape needs a new \"since\"", name, p, r, e.Params, e.Results)
		}
	}
	for name := range l.Functions {
		if _, ok := have[name]; !ok {
			t.Errorf("%s: in the list, but the till does not register it", name)
		}
	}
}

func TestHostFunctionListVersionsAreReleases(t *testing.T) {
	l := readHostFunctionList(t)
	plain := func(what, v string) {
		p, ok := parseTillVersion(v)
		if !ok || fmt.Sprintf("%d.%d.%d", p[0], p[1], p[2]) != v {
			t.Errorf("%s: %q is not a plain release like 0.46.1", what, v)
		}
		if p == placeholderMinTill {
			t.Errorf("%s: %q is the placeholder for any till", what, v)
		}
	}
	plain("oldest_counted_till", l.OldestCountedTill)
	for name, e := range l.Functions {
		plain(name, e.Since)
	}
}

// A released entry is never changed or removed.
func TestReleasedHostFunctionsStayAsTheyAre(t *testing.T) {
	l := readHostFunctionList(t)
	if sum := releasedSum(l, frozenThrough); sum != frozenSum {
		t.Errorf("the entries up to %s changed: sum is %s, want %s. They describe tills that shops run and must stay as they are", frozenThrough, sum, frozenSum)
	}
}

func TestReleasedSumSeesEveryChange(t *testing.T) {
	list := func(change func(map[string]hostFunction)) string {
		m := map[string]hostFunction{
			"a": {Since: "0.10.0", Params: []string{"i32"}, Results: []string{}},
			"b": {Since: "0.9.0", Params: []string{}, Results: []string{"i32"}},
			"c": {Since: "0.47.0", Params: []string{}, Results: []string{}},
		}
		change(m)
		return releasedSum(hostFunctionList{Functions: m}, "0.46.1")
	}
	same := list(func(map[string]hostFunction) {})
	if got := list(func(m map[string]hostFunction) { m["c"] = hostFunction{Since: "0.48.0"} }); got != same {
		t.Error("an entry that is not released yet must stay free to change")
	}
	for what, change := range map[string]func(map[string]hostFunction){
		"since":   func(m map[string]hostFunction) { e := m["a"]; e.Since = "0.11.0"; m["a"] = e },
		"to now":  func(m map[string]hostFunction) { e := m["a"]; e.Since = "0.47.0"; m["a"] = e },
		"shape":   func(m map[string]hostFunction) { e := m["b"]; e.Results = []string{"i64"}; m["b"] = e },
		"removed": func(m map[string]hostFunction) { delete(m, "b") },
		"added":   func(m map[string]hostFunction) { m["d"] = hostFunction{Since: "0.10.0"} },
	} {
		if list(change) == same {
			t.Errorf("%s: a change of a released entry went unseen", what)
		}
	}
}

// releasedSum is the checksum over the entries whose release is not newer
// than through.
func releasedSum(l hostFunctionList, through string) string {
	last, _ := parseTillVersion(through)
	names := []string{}
	for name, e := range l.Functions {
		if v, ok := parseTillVersion(e.Since); ok && slices.Compare(v[:], last[:]) <= 0 {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		e := l.Functions[name]
		fmt.Fprintf(h, "%s %s (%s) (%s)\n", name, e.Since, strings.Join(e.Params, " "), strings.Join(e.Results, " "))
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}
