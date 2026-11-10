package lower

import (
	"errors"
	"testing"

	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/wasm"
)

// TestStackExhaustion runs recursion that never ends, with small frames and
// with frames near the largest allowed, and checks that each traps through the
// guard region below the stack and leaves the store usable.
func TestStackExhaustion(t *testing.T) {
	// (func (param i32) (result i32) (local i64 * n) local.get 0 i32.const 1
	// i32.add call self), and one that returns its argument.
	recurse := func(self byte, locals uint64) []byte {
		body := []byte{}
		if locals == 0 {
			body = append(body, 0)
		} else {
			body = append(append(append(body, 1), uleb(locals)...), 0x7e)
		}
		return append(body, 0x20, 0, 0x41, 1, 0x6a, 0x10, self, 0x0b)
	}
	bodies := [][]byte{recurse(0, 0), recurse(1, 4000), {0, 0x20, 0, 0x0b}}
	names := []string{"small", "big", "id"}
	var funcs, exports, code [][]byte
	for i, b := range bodies {
		funcs = append(funcs, []byte{0})
		exports = append(exports, append(append(uleb(uint64(len(names[i]))), names[i]...), 0, byte(i)))
		code = append(code, append(uleb(uint64(len(b))), b...))
	}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, longSection(1, vector([][]byte{{0x60, 1, 0x7f, 1, 0x7f}}))...)
	module = append(module, longSection(3, vector(funcs))...)
	module = append(module, longSection(7, vector(exports))...)
	module = append(module, longSection(10, vector(code))...)
	m, err := wasm.Decode(module)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}

	// demote puts the locals in stack memory, so "big" builds a frame of
	// about 32 KB, the most nyanjit gives stack areas.
	for name, opt := range map[string]Options{"default": {}, "memory locals": {demote: 1}} {
		t.Run(name, func(t *testing.T) {
			image, err := Compile(m, opt)
			if err != nil {
				t.Fatal(err)
			}
			w := newWorld(t, "", opt)
			in, err := w.store.Instantiate(image.Desc, mapCode(t, image.Text), w)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{"small", "big", "small", "big"} {
				_, err := in.Invoke(f, []uint64{0})
				var trap *rt.TrapError
				if !errors.As(err, &trap) || trap.Code != rt.TrapStackExhausted {
					t.Fatalf("%s: got %v, want a stack exhaustion trap", f, err)
				}
				got, err := in.Invoke("id", []uint64{7})
				if err != nil || len(got) != 1 || got[0] != 7 {
					t.Fatalf("after %s: id(7) = %v, %v", f, got, err)
				}
			}
		})
	}
}
