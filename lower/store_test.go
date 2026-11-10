package lower

import (
	"errors"
	"testing"

	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/wasm"
)

// TestStoreAcrossEndWritesNothing stores across the end of memory at every
// misalignment, and checks that each store traps without writing the part
// that is in bounds.
func TestStoreAcrossEndWritesNothing(t *testing.T) {
	stores := []struct {
		name      string
		size, off int
		body      []byte
	}{
		{"s16", 2, 0, []byte{0x20, 0, 0x41, 0, 0x3b, 0, 0}},
		{"s32", 4, 0, []byte{0x20, 0, 0x41, 0, 0x36, 0, 0}},
		{"s32off", 4, 4, []byte{0x20, 0, 0x41, 0, 0x36, 0, 4}},
		{"s64", 8, 0, []byte{0x20, 0, 0x42, 0, 0x37, 0, 0}},
		{"s128", 16, 0, append(append([]byte{0x20, 0, 0xfd, 0x0c}, make([]byte, 16)...), 0xfd, 0x0b, 0, 0)},
	}
	var funcs, exports, code [][]byte
	for i, s := range stores {
		funcs = append(funcs, []byte{0})
		exports = append(exports, append(append(uleb(uint64(len(s.name))), s.name...), 0, byte(i)))
		body := append(append([]byte{0}, s.body...), 0x0b)
		code = append(code, append(uleb(uint64(len(body))), body...))
	}
	funcs = append(funcs, []byte{1})
	exports = append(exports, []byte{4, 'l', 'o', 'a', 'd', 0, byte(len(stores))})
	load := []byte{0, 0x20, 0, 0x29, 0, 0, 0x0b}
	code = append(code, append(uleb(uint64(len(load))), load...))
	const end = 65536
	data := append([]byte{0, 0x41}, sleb(end-16)...)
	data = append(data, 0x0b, 16)
	for i := range 16 {
		data = append(data, byte(i+1))
	}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, longSection(1, vector([][]byte{{0x60, 1, 0x7f, 0}, {0x60, 1, 0x7f, 1, 0x7e}}))...)
	module = append(module, longSection(3, vector(funcs))...)
	module = append(module, longSection(5, vector([][]byte{{0, 1}}))...)
	module = append(module, longSection(7, vector(exports))...)
	module = append(module, longSection(10, vector(code))...)
	module = append(module, longSection(11, vector([][]byte{data}))...)
	m, err := wasm.Decode(module)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	image, err := Compile(m, Options{})
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, "", Options{})
	in, err := w.store.Instantiate(image.Desc, mapCode(t, image.Text), w)
	if err != nil {
		t.Fatal(err)
	}
	want := []uint64{0x0807060504030201, 0x100f0e0d0c0b0a09}
	for _, s := range stores {
		for k := 1; k < s.size; k++ {
			a := uint64(end - s.size - s.off + k)
			_, err := in.Invoke(s.name, []uint64{a})
			var trap *rt.TrapError
			if !errors.As(err, &trap) || trap.Code != rt.TrapMemoryOutOfBounds {
				t.Errorf("%s(%d): %v", s.name, a, err)
			}
			for i, w := range want {
				if got, err := in.Invoke("load", []uint64{end - 16 + 8*uint64(i)}); err != nil || got[0] != w {
					t.Errorf("after %s(%d): word %d = %#x, %v", s.name, a, i, got, err)
				}
			}
		}
	}
}
