package lower

import (
	"errors"
	"fmt"
	"testing"

	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/wasm"
)

// TestOutOfBoundsStoreWritesNothing stores across the end of memory at every
// split and checks that the trapping store left the bytes below the end alone,
// as Wasm requires; a store straddling an inaccessible page may otherwise be
// partly performed by the hardware.
func TestOutOfBoundsStoreWritesNothing(t *testing.T) {
	memarg := []byte{0, 0}
	get := []byte{0x20, 0, 0x20, 1}
	bodies := [][]byte{
		append(append(get, 0x3a), memarg...),               // store8 (i32, i32)
		append(append(get, 0x3d), memarg...),               // i64.store16
		append(append(get, 0x3e), memarg...),               // i64.store32
		append(append(get, 0x37), memarg...),               // i64.store
		append(append(get, 0xfd, 18, 0xfd, 11), memarg...), // i64x2.splat; v128.store
		append([]byte{0x20, 0, 0x2d}, memarg...),           // i32.load8_u
	}
	types := [][]byte{{0x60, 2, 0x7f, 0x7f, 0}, {0x60, 2, 0x7f, 0x7e, 0}, {0x60, 1, 0x7f, 1, 0x7f}}
	funcTypes := []byte{0, 1, 1, 1, 1, 2}
	var funcs, exports, code [][]byte
	for i, b := range bodies {
		funcs = append(funcs, []byte{funcTypes[i]})
		name := fmt.Sprintf("f%d", i)
		exports = append(exports, append(append(uleb(uint64(len(name))), name...), 0, byte(i)))
		body := append(append([]byte{0}, b...), 0x0b)
		code = append(code, append(uleb(uint64(len(body))), body...))
	}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, longSection(1, vector(types))...)
	module = append(module, longSection(3, vector(funcs))...)
	module = append(module, longSection(5, vector([][]byte{{0, 1}}))...)
	module = append(module, longSection(7, vector(exports))...)
	module = append(module, longSection(10, vector(code))...)
	m, err := wasm.Decode(module)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}

	const end = 1 << 16
	for name, opt := range map[string]Options{"default": {}, "checked": {checkLoads: true}} {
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
			call := func(f string, args ...uint64) ([]uint64, error) { return in.Invoke(f, args) }
			for i, size := range []uint64{2, 4, 8, 16} {
				for over := uint64(1); over < size; over++ {
					addr := end - size + over
					for a := addr; a < end; a++ {
						if _, err := call("f0", a, 0x11); err != nil {
							t.Fatal(err)
						}
					}
					_, err := call(fmt.Sprintf("f%d", i+1), addr, 0xffffffffffffffff)
					var trap *rt.TrapError
					if !errors.As(err, &trap) || trap.Code != rt.TrapMemoryOutOfBounds {
						t.Fatalf("%d-byte store at %#x: got %v, want an out-of-bounds trap", size, addr, err)
					}
					for a := addr; a < end; a++ {
						got, err := call("f5", a)
						if err != nil {
							t.Fatal(err)
						}
						if got[0] != 0x11 {
							t.Errorf("%d-byte store at %#x wrote %#x at %#x", size, addr, got[0], a)
						}
					}
				}
				// The same store just inside the end works.
				if _, err := call(fmt.Sprintf("f%d", i+1), end-size, 0); err != nil {
					t.Errorf("%d-byte store at %#x: %v", size, end-size, err)
				}
			}
		})
	}
}
