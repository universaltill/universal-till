package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/tetratelabs/wazero"
)

// ut-docs#8952: a version that needs a till function this till does not have
// loads, but fails on its first payment. It must never replace the version
// that runs.

// wasmImport is one import of a test module. kind 0 is a function.
type wasmImport struct {
	module, name    string
	kind            byte
	params, results []byte
}

const (
	i32 = 0x7f
	i64 = 0x7e
)

// wasmModule is a small valid module that has just these imports.
func wasmModule(imports ...wasmImport) []byte {
	str := func(s string) []byte { return append([]byte{byte(len(s))}, s...) }
	section := func(id byte, body []byte) []byte {
		n := len(body)
		return append([]byte{id, byte(n&0x7f) | 0x80, byte(n >> 7)}, body...)
	}
	types, imps := []byte{byte(len(imports))}, []byte{byte(len(imports))}
	for i, im := range imports {
		types = append(types, 0x60, byte(len(im.params)))
		types = append(append(types, im.params...), byte(len(im.results)))
		types = append(types, im.results...)
		imps = append(append(append(imps, str(im.module)...), str(im.name)...), im.kind)
		if im.kind == 0 {
			imps = append(imps, byte(i))
		} else {
			imps = append(imps, 0, 1) // a memory with at least one page
		}
	}
	out := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	return append(append(out, section(1, types)...), section(2, imps)...)
}

var (
	knownImport = wasmImport{module: "ut", name: "log_write", params: []byte{i32, i32}}
	newerImport = wasmImport{module: "ut", name: "no_till_has_this", results: []byte{i32}}
)

// serve is a marketplace that offers a signed wasm version with this module.
func (f *fitTill) serve(version string, module []byte) *httptest.Server {
	m := &Manifest{ID: fitID, Name: "Fits", Version: version, Entrypoint: "./plugin.wasm", Executable: "plugin.wasm",
		Runtime: "wasm", CanonicalType: "page", DeviceArch: "any", MinPOSVersion: "0.1.0"}
	files := []testPkgFile{{name: "plugin.wasm", data: module, mode: 0o644}}
	signTestManifest(f.t, m, f.priv, files)
	artifact := tarGzPackage(f.t, m, files)
	srv := marketplaceInstallTestServer(f.t, artifact, map[string]any{"error": nil, "data": map[string]any{
		"token": "tok", "bundle_url": "", "release_id": "r", "version": version,
		"checksum_sha256": checksumSHA256Hex(f.t, artifact), "signature": m.Signature, "resumable_supported": true}})
	f.t.Cleanup(srv.Close)
	return srv
}

func wantMissingFunction(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrTillTooOld) {
		t.Fatalf("err = %v, want ErrTillTooOld", err)
	}
	if got := ClassifyInstallError(err, true); got.MessageKey != TillTooOldMsgID || got.Retryable || got.Status != http.StatusConflict {
		t.Errorf("the manager reads %+v", got)
	}
}

func TestInstall_KeepsTheRunningVersionWhenAFunctionIsMissing(t *testing.T) {
	f := newFitTill(t)
	install := func(version string, module []byte) error {
		_, err := f.installer(f.serve(version, module).URL).Install(context.Background(), fitRequest(version))
		return err
	}
	if err := install("1.0.0", wasmModule(knownImport)); err != nil {
		t.Fatal(err)
	}
	for name, im := range map[string]wasmImport{
		"no such function":  newerImport,
		"another form":      {module: "ut", name: "log_write", params: []byte{i32, i64}},
		"no such module":    {module: "ut2", name: "log_write", params: []byte{i32, i32}},
		"not a function":    {module: "ut", name: "log_write", kind: 2},
		"unknown to system": {module: "wasi_snapshot_preview1", name: "no_such_call", results: []byte{i32}},
	} {
		t.Run(name, func(t *testing.T) {
			err := install("1.1.0", wasmModule(knownImport, im))
			wantMissingFunction(t, err)
			if v := f.installed(); v != "1.0.0" {
				t.Errorf("installed %s, want 1.0.0 kept", v)
			}
		})
	}
	if err := install("1.2.0", wasmModule(knownImport)); err != nil || f.installed() != "1.2.0" {
		t.Errorf("a version that fits: %v, installed %s", err, f.installed())
	}
}

func TestInstallFromStore_KeepsTheRunningVersionWhenAFunctionIsMissing(t *testing.T) {
	f := newFitTill(t)
	if _, err := f.installer(f.serve("1.0.0", wasmModule(knownImport)).URL).Install(context.Background(), fitRequest("")); err != nil {
		t.Fatal(err)
	}
	inst := f.installer(f.serve("1.1.0", wasmModule(newerImport)).URL)
	if _, err := inst.DownloadToStore(context.Background(), fitRequest("")); err != nil {
		t.Fatal(err)
	}
	_, err := inst.InstallFromStore(context.Background(), "listing-fits", "verified")
	wantMissingFunction(t, err)
	if v := f.installed(); v != "1.0.0" {
		t.Errorf("installed %s, want 1.0.0 kept", v)
	}
}

func TestImport_RefusesAPluginWithAMissingFunction(t *testing.T) {
	imp, base := newTestImporter(t)
	var m map[string]any
	if err := json.Unmarshal(validImportManifest("com.test.missing"), &m); err != nil {
		t.Fatal(err)
	}
	m["runtime"], m["entrypoint"] = "wasm", "./bin/plugin.wasm"
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "plugin.zip")
	writeZipArchive(t, archive, map[string][]byte{"manifest.json": raw, "bin/plugin.wasm": wasmModule(newerImport)})
	_, err = imp.Import(t.Context(), &ImportRequest{FilePath: archive, TrustLevel: "untrusted", Uploader: "tester", SkipSignature: true})
	wantMissingFunction(t, err)
	if _, err := os.Stat(filepath.Join(base, "com.test.missing")); !os.IsNotExist(err) {
		t.Errorf("files were left behind: %v", err)
	}
}

// The reader agrees with wazero on a real plugin module, and every function
// in it is one the till has.
func TestReadWasmImports_LikeTheRuntime(t *testing.T) {
	raw, err := os.ReadFile(buildHostfnGuest(t))
	if err != nil {
		t.Fatal(err)
	}
	needs, err := readWasmImports(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
	defer rt.Close(ctx)
	mod, err := rt.CompileModule(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	want := mod.ImportedFunctions()
	if len(want) == 0 || len(needs) != len(want) {
		t.Fatalf("read %d imports, the runtime sees %d", len(needs), len(want))
	}
	has, err := tillFunctions()
	if err != nil {
		t.Fatal(err)
	}
	for i, def := range want {
		module, name, _ := def.Import()
		n := needs[i]
		if n.name != module+"."+name || !n.isFunc || !slices.Equal(n.params, def.ParamTypes()) || !slices.Equal(n.results, def.ResultTypes()) {
			t.Errorf("import %d: read %+v, the runtime sees %s.%s %v %v", i, n, module, name, def.ParamTypes(), def.ResultTypes())
		}
		if _, ok := has[n.name]; !ok {
			t.Errorf("%s: the till has it, the check says no", n.name)
		}
	}
}

// A damaged file is an error, never a panic or an endless loop.
func TestReadWasmImports_DamagedModule(t *testing.T) {
	good := wasmModule(knownImport, newerImport, wasmImport{module: "ut", name: "m", kind: 2})
	if needs, err := readWasmImports(good); err != nil || len(needs) != 3 {
		t.Fatalf("good module: %v %v", needs, err)
	}
	for n := range good {
		_, _ = readWasmImports(good[:n])
		for _, b := range []byte{0x00, 0x7f, 0x80, 0xff} {
			bad := slices.Clone(good)
			bad[n] = b
			_, _ = readWasmImports(bad)
		}
	}
	for name, raw := range map[string][]byte{"empty": nil, "text": []byte("not a wasm module"), "cut": good[:len(good)-1]} {
		if _, err := readWasmImports(raw); err == nil {
			t.Errorf("%s: read without an error", name)
		}
	}
}
