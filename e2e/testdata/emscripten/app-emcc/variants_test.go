package emtest

import (
	"errors"
	"testing"

	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/rt/emscripten"
)

func TestEntryPoints(t *testing.T) {
	want := expected(t, "hello.txt")
	for name, fn := range map[string]instantiate{"O0": instantiateHelloo0, "start": instantiateHellostart, "imported memory": instantiateHelloimported} {
		t.Run(name, func(t *testing.T) {
			r := run(t, fn, helloConfig())
			if r.err != nil {
				t.Fatal(r.err)
			}
			if r.stdout != want {
				t.Errorf("stdout:\n%s\nwant:\n%s", r.stdout, want)
			}
			if r.code != 7 {
				t.Errorf("exit status %d", r.code)
			}
		})
	}
}

// TestDynamicLinking runs a main module built for dynamic linking, both as
// Emscripten links one now and as position-independent code, the way PGlite
// is built, and calls it back through functions the host adds to its table.
func TestDynamicLinking(t *testing.T) {
	binary := rt.Sig{Params: []byte{rt.I32, rt.I32}, Results: []byte{rt.I32}}
	for name, fn := range map[string]instantiate{"main module": instantiateDylink, "position-independent": instantiateDylinkpic} {
		t.Run(name, func(t *testing.T) {
			m := compare(t, fn, "dylink").module
			call := func(name string, args ...uint64) (int32, error) {
				out, err := m.Call(name, args...)
				if err != nil || len(out) == 0 {
					return 0, err
				}
				return int32(out[0]), nil
			}
			add, err := m.AddFunction(binary, func(_ *emscripten.Module, args, results []uint64) error {
				results[0] = uint64(uint32(int32(args[0]) + 10*int32(args[1])))
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := call("set_callback", uint64(add)); err != nil {
				t.Fatal(err)
			}
			if got, err := call("apply", 4, 5); err != nil || got != 54 {
				t.Errorf("apply through the host = %d, %v", got, err)
			}
			// The callback longjmps back to apply's setjmp through Go frames.
			bail, err := m.AddFunction(binary, func(m *emscripten.Module, _, _ []uint64) error {
				_, err := m.Call("bail")
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			call("set_callback", uint64(bail))
			if got, err := call("apply", 1, 2); err != nil || got != -1 {
				t.Errorf("apply with a longjmp = %d, %v", got, err)
			}
			// With no setjmp active, the longjmp reaches the host.
			if _, err := call("bail"); !errors.Is(err, emscripten.ErrLongjmp) {
				t.Errorf("bail = %v", err)
			}
			boom := errors.New("boom")
			failing, err := m.AddFunction(binary, func(*emscripten.Module, []uint64, []uint64) error { return boom })
			if err != nil {
				t.Fatal(err)
			}
			call("set_callback", uint64(failing))
			if _, err := call("apply", 1, 2); !errors.Is(err, boom) {
				t.Errorf("a failing callback: %v", err)
			}
			call("set_callback", uint64(add))
			if got, err := call("apply", 1, 1); err != nil || got != 11 {
				t.Errorf("apply afterwards = %d, %v", got, err)
			}
		})
	}
}

// TestSIMD runs a module built with -msimd128: intrinsics across the lane
// shapes, and SQLite with the loops the compiler vectorized.
func TestSIMD(t *testing.T) {
	compare(t, instantiateSimd, "simd")
	compare(t, instantiateSqlsimd, "sql")
}
