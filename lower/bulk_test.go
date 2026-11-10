package lower

import (
	"errors"
	"testing"

	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/wasm"
)

// TestBulkMemoryKeepsRegisters runs memory.copy and memory.fill large enough
// to take the runtime's long paths, with values live in every callee-saved
// register across them, and their bounds traps.
func TestBulkMemoryKeepsRegisters(t *testing.T) {
	const live = 12
	big := func(i int32) []byte { return append([]byte{0x41}, sleb(int64(i))...) }
	var f0 []byte
	for i := range live {
		// local i+1 = x*(i+1) + g
		f0 = append(f0, 0x20, 0, 0x42)
		f0 = append(f0, sleb(int64(i+1))...)
		f0 = append(f0, 0x7e, 0x23, 0, 0x7c, 0x21, byte(i+1))
	}
	f0 = append(f0, big(0)...)
	f0 = append(f0, big(7)...)
	f0 = append(f0, big(65536)...)
	f0 = append(f0, 0xfc, 0x0b, 0) // memory.fill 0 7 65536
	f0 = append(f0, big(65536)...)
	f0 = append(f0, big(0)...)
	f0 = append(f0, big(65536)...)
	f0 = append(f0, 0xfc, 0x0a, 0, 0) // memory.copy 65536 0 65536
	f0 = append(f0, big(0)...)
	f0 = append(f0, big(0)...)
	f0 = append(f0, big(65536)...)
	f0 = append(f0, 0xfc, 0x0b, 0) // memory.fill 0 0 65536
	f0 = append(f0, 0x23, 0)
	for i := range live {
		f0 = append(f0, 0x20, byte(i+1), 0x7c)
	}
	f0 = append(f0, big(65544)...)
	f0 = append(f0, 0x29, 3, 0, 0x7c) // + i64.load 65544
	f0 = append(f0, big(8)...)
	f0 = append(f0, 0x29, 3, 0, 0x7c) // + i64.load 8
	f1 := append(append([]byte{0x20, 0, 0xa7}, big(0)...), big(16)...)
	f1 = append(f1, 0xfc, 0x0a, 0, 0, 0x42, 0) // memory.copy x 0 16; 0
	f2 := append(append([]byte{0x20, 0, 0xa7}, big(1)...), big(16)...)
	f2 = append(f2, 0xfc, 0x0b, 0, 0x42, 0) // memory.fill x 1 16; 0
	f3 := append(big(0), 0x20, 0, 0xa7)
	f3 = append(f3, big(16)...)
	f3 = append(f3, 0xfc, 0x0a, 0, 0, 0x42, 0) // memory.copy 0 x 16; 0
	bodies := [][]byte{f0, f1, f2, f3}
	var funcs, exports, code [][]byte
	for i, b := range bodies {
		funcs = append(funcs, []byte{0})
		name := []byte{'f', '0' + byte(i)}
		exports = append(exports, append(append(uleb(uint64(len(name))), name...), 0, byte(i)))
		locals := []byte{0}
		if i == 0 {
			locals = []byte{1, live, 0x7e}
		}
		body := append(append(locals, b...), 0x0b)
		code = append(code, append(uleb(uint64(len(body))), body...))
	}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, longSection(1, vector([][]byte{{0x60, 1, 0x7e, 1, 0x7e}}))...)
	module = append(module, longSection(3, vector(funcs))...)
	module = append(module, longSection(5, vector([][]byte{{0, 2}}))...)
	module = append(module, longSection(6, vector([][]byte{{0x7e, 1, 0x42, 5, 0x0b}}))...)
	module = append(module, longSection(7, vector(exports))...)
	module = append(module, longSection(10, vector(code))...)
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
	const x, g = 1000003, 5
	got, err := in.Invoke("f0", []uint64{x})
	if err != nil {
		t.Fatal(err)
	}
	if want := uint64(x*live*(live+1)/2 + live*g + g + 0x0707070707070707); got[0] != want {
		t.Errorf("f0: got %#x, want %#x", got[0], want)
	}
	for _, c := range []struct {
		f    string
		x    uint64
		trap bool
	}{
		{"f1", 2*65536 - 16, false}, {"f1", 2*65536 - 15, true}, {"f1", 1<<32 - 1, true},
		{"f2", 2*65536 - 16, false}, {"f2", 2*65536 - 15, true}, {"f2", 1<<32 - 1, true},
		{"f3", 2*65536 - 16, false}, {"f3", 2*65536 - 15, true}, {"f3", 1<<32 - 1, true},
	} {
		_, err := in.Invoke(c.f, []uint64{c.x})
		var trap *rt.TrapError
		if c.trap != (errors.As(err, &trap) && trap.Code == rt.TrapMemoryOutOfBounds) || !c.trap && err != nil {
			t.Errorf("%s(%#x): %v", c.f, c.x, err)
		}
	}
	if got, err := in.Invoke("f0", []uint64{x}); err != nil || got[0] != uint64(x*live*(live+1)/2+live*g+g+0x0707070707070707) {
		t.Errorf("f0 after traps: %v %v", got, err)
	}
}
