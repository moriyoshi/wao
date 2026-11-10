package lower

import (
	"fmt"
	"testing"

	"github.com/moriyoshi/wao/wasm"
)

// TestNarrowSignExtension checks i32 values sign-extended from 8 and 16 bits
// and then widened or compared signed.
func TestNarrowSignExtension(t *testing.T) {
	memarg := []byte{0, 0}
	bodies := [][]byte{
		{0x20, 0, 0xc0, 0xac}, // i64.extend_i32_s (i32.extend8_s x)
		{0x20, 0, 0xc1, 0xac}, // i64.extend_i32_s (i32.extend16_s x)
		append([]byte{0x20, 0, 0x2c}, append(memarg, 0x41, 0, 0x48, 0xad)...),                      // i64.extend_i32_u (i32.load8_s x < 0)
		append([]byte{0x20, 0, 0x2e}, append(memarg, 0xac)...),                                     // i64.extend_i32_s (i32.load16_s x)
		append(append([]byte{0x20, 0, 0x2c}, memarg...), 0x04, 0x7e, 0x42, 1, 0x05, 0x42, 2, 0x0b), // if (i32.load8_s x) 1 else 2, as i64
		append([]byte{0x20, 0, 0x20, 1, 0x3a}, append(memarg, 0x42, 0)...),                         // i32.store8 x y; 0
		// Compares and masks that use the narrow load instead of its extension.
		{0x20, 0, 0x2d, 0, 0, 0xc0, 0x41, 0, 0x48, 0x04, 0x7e, 0x42, 1, 0x05, 0x42, 2, 0x0b}, // if (i32.extend8_s (i32.load8_u x)) < 0 1 else 2
		{0x20, 0, 0x2e, 1, 0, 0x41, 0, 0x4e, 0x04, 0x7e, 0x42, 1, 0x05, 0x42, 2, 0x0b},       // if (i32.load16_s x) >= 0 1 else 2
		{0x20, 0, 0x2c, 0, 0, 0xad, 0x42, 0xff, 0, 0x83},                                     // i64.and (i64.extend_i32_u (i32.load8_s x)) 0x7f
		{0x20, 0, 0x2c, 0, 0, 0x41, 0xff, 1, 0x71, 0xad},                                     // i64.extend_i32_u (i32.and (i32.load8_s x) 0xff)
		{0x20, 0, 0x2d, 0, 0, 0xc0, 0x41, 0x80, 1, 0x71, 0xac},                               // i64.extend_i32_s (i32.and (i32.extend8_s (i32.load8_u x)) 0x80)
		{0x20, 0, 0x30, 0, 0, 0x42, 0, 0x53, 0x04, 0x7e, 0x42, 1, 0x05, 0x42, 2, 0x0b},       // if (i64.load8_s x) < 0 1 else 2
	}
	types := [][]byte{{0x60, 1, 0x7f, 1, 0x7e}, {0x60, 2, 0x7f, 0x7f, 1, 0x7e}}
	var funcs, exports, code [][]byte
	for i, b := range bodies {
		ty := byte(0)
		if i == 5 {
			ty = 1
		}
		funcs = append(funcs, []byte{ty})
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
	image, err := Compile(m, Options{})
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, "", Options{})
	in, err := w.store.Instantiate(image.Desc, mapCode(t, image.Text), w)
	if err != nil {
		t.Fatal(err)
	}
	call := func(f string, args ...uint64) uint64 {
		t.Helper()
		got, err := in.Invoke(f, args)
		if err != nil {
			t.Fatal(err)
		}
		return got[0]
	}
	for _, x := range []uint32{0, 1, 0x7f, 0x80, 0xff, 0x17f, 0x7fff, 0x8000, 0xffff, 0x18000, 0x7fffff80, 0xffffff80, 0xffffffff} {
		if got, want := call("f0", uint64(x)), uint64(int64(int8(x))); got != want {
			t.Errorf("extend8 %#x: got %#x, want %#x", x, got, want)
		}
		if got, want := call("f1", uint64(x)), uint64(int64(int16(x))); got != want {
			t.Errorf("extend16 %#x: got %#x, want %#x", x, got, want)
		}
		call("f5", 16, uint64(x))
		call("f5", 17, uint64(x>>8))
		lt := uint64(0)
		if int8(x) < 0 {
			lt = 1
		}
		if got := call("f2", 16); got != lt {
			t.Errorf("load8_s %#x < 0: got %d, want %d", x&0xff, got, lt)
		}
		if got, want := call("f3", 16), uint64(int64(int16(x))); got != want {
			t.Errorf("load16_s %#x: got %#x, want %#x", x&0xffff, got, want)
		}
		ifv := uint64(2)
		if int8(x) != 0 {
			ifv = 1
		}
		if got := call("f4", 16); got != ifv {
			t.Errorf("if load8_s %#x: got %d, want %d", x&0xff, got, ifv)
		}
		b, h := int8(x), int16(x)
		pick := func(c bool) uint64 {
			if c {
				return 1
			}
			return 2
		}
		for _, c := range []struct {
			f    string
			want uint64
		}{
			{"f6", pick(b < 0)}, {"f7", pick(h >= 0)}, {"f11", pick(b < 0)},
			{"f8", uint64(uint8(b) & 0x7f)}, {"f9", uint64(uint8(b))}, {"f10", uint64(int64(int32(b) & 0x80))},
		} {
			if got := call(c.f, 16); got != c.want {
				t.Errorf("%s with %#x: got %#x, want %#x", c.f, x&0xffff, got, c.want)
			}
		}
	}
}
