package plugins

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"

	"github.com/universaltill/universal-till/internal/logging"
)

// refuseMissingFunctions refuses a wasm version that needs a function this
// till does not have, or has in another form. Such a module compiles and
// loads, but every call of it fails, a card payment included (ut-docs#8952).
// min_pos_version should already say so; this is the check that does not
// depend on it. dir holds the verified, not yet installed files, so a refusal
// leaves the running version as it is.
//
// The error is ErrTillTooOld: a newer till is what helps, so every caller
// already has the right message and does not try again and again.
func refuseMissingFunctions(m *Manifest, dir string) error {
	if m.Runtime != "wasm" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, strings.TrimPrefix(m.Entrypoint, "./")))
	if err != nil {
		return fmt.Errorf("read the wasm module: %w", err)
	}
	needs, err := readWasmImports(raw)
	if err != nil {
		// Not a module that can be compiled: the loader reports that.
		logging.L().Warnf("plugin %s@%s: cannot read what its module needs: %v", m.ID, m.Version, err)
		return nil
	}
	has, err := tillFunctions()
	if err != nil {
		return fmt.Errorf("list the till's functions: %w", err)
	}
	var missing []string
	for _, n := range needs {
		if f, ok := has[n.name]; !ok || !n.isFunc || !slices.Equal(f.params, n.params) || !slices.Equal(f.results, n.results) {
			missing = append(missing, n.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: %s %s needs %s, which this till does not have in that form", ErrTillTooOld, m.ID, m.Version, strings.Join(missing, ", "))
	}
	return nil
}

type wasmSignature struct{ params, results []api.ValueType }

// wasmNeed is one import of a module; name is "module.function".
type wasmNeed struct {
	name   string
	isFunc bool
	wasmSignature
}

// tillFunctions are the functions this very build gives a plugin, taken from
// the registration itself, so they cannot differ from it.
var tillFunctions = sync.OnceValues(func() (map[string]wasmSignature, error) {
	ctx := context.Background()
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
	defer rt.Close(ctx)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		return nil, err
	}
	if err := instantiateHostModule(ctx, rt); err != nil {
		return nil, err
	}
	out := map[string]wasmSignature{}
	for _, module := range []string{wasi_snapshot_preview1.ModuleName, "ut"} {
		for name, def := range rt.Module(module).ExportedFunctionDefinitions() {
			out[module+"."+name] = wasmSignature{def.ParamTypes(), def.ResultTypes()}
		}
	}
	return out, nil
})

var errWasmImports = errors.New("not a readable wasm module")

// readWasmImports reads the type and import sections of a module. It does not
// compile it: that takes seconds on a small till.
func readWasmImports(raw []byte) (needs []wasmNeed, err error) {
	if len(raw) < 8 || string(raw[:8]) != "\x00asm\x01\x00\x00\x00" {
		return nil, errWasmImports
	}
	var types []wasmSignature
	r := &wasmReader{b: raw[8:]}
	for len(r.b) > 0 && !r.bad {
		id := r.byte()
		body := &wasmReader{b: r.take(r.num())}
		if r.bad {
			break
		}
		switch id {
		case 1:
			for n := body.num(); n > 0 && !body.bad; n-- {
				if body.byte() != 0x60 {
					return nil, errWasmImports
				}
				types = append(types, wasmSignature{body.take(body.num()), body.take(body.num())})
			}
		case 2:
			for n := body.num(); n > 0 && !body.bad; n-- {
				module := body.take(body.num())
				name := body.take(body.num())
				need := wasmNeed{name: string(module) + "." + string(name)}
				switch body.byte() {
				case 0: // function
					i := body.num()
					if body.bad || i >= uint64(len(types)) {
						return nil, errWasmImports
					}
					need.isFunc, need.wasmSignature = true, types[i]
				case 1: // table: element type, limits
					body.byte()
					body.limits()
				case 2: // memory
					body.limits()
				case 3: // global: value type, mutable
					body.take(2)
				default:
					return nil, errWasmImports
				}
				needs = append(needs, need)
			}
		}
		if body.bad {
			return nil, errWasmImports
		}
	}
	if r.bad {
		return nil, errWasmImports
	}
	return needs, nil
}

// wasmReader reads the module format; bad is set once it runs out of bytes.
type wasmReader struct {
	b   []byte
	bad bool
}

func (r *wasmReader) take(n uint64) []byte {
	if r.bad || n > uint64(len(r.b)) {
		r.bad = true
		return nil
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *wasmReader) byte() byte {
	if b := r.take(1); len(b) == 1 {
		return b[0]
	}
	return 0
}

func (r *wasmReader) num() uint64 {
	v, n := binary.Uvarint(r.b)
	if r.bad || n <= 0 {
		r.bad = true
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *wasmReader) limits() {
	hasMax := r.byte()&1 == 1
	r.num()
	if hasMax {
		r.num()
	}
}
