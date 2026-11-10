package lower

import (
	"fmt"
	"testing"

	"github.com/moriyoshi/wao/wasm"
)

// TestShiftedSums checks adds, ands, ors and xors of a left shift by a
// constant, which nyanjit may fold into a shifted register operand, and masks
// of such shifts.
func TestShiftedSums(t *testing.T) {
	bodies := []struct {
		i64    bool
		locals []byte
		code   []byte
		want   func(x, y uint64) uint64
	}{
		// (x << 8) | i32.load8_u y
		{code: []byte{0x20, 0, 0x41, 8, 0x74, 0x20, 1, 0x2d, 0, 0, 0x72}, want: func(x, y uint64) uint64 { return uint64(uint32(x<<8) | uint32(y&0xff)) }},
		// (x << 8) | y: y may overlap
		{code: []byte{0x20, 0, 0x41, 8, 0x74, 0x20, 1, 0x72}, want: func(x, y uint64) uint64 { return uint64(uint32(x<<8) | uint32(y)) }},
		// (x << 8) ^ (y & 0xff)
		{code: []byte{0x20, 0, 0x41, 8, 0x74, 0x20, 1, 0x41, 0xff, 1, 0x71, 0x73}, want: func(x, y uint64) uint64 { return uint64(uint32(x<<8) ^ uint32(y&0xff)) }},
		// (x << 4) | (y & 0xff): the mask is wider than the shift
		{code: []byte{0x20, 0, 0x41, 4, 0x74, 0x20, 1, 0x41, 0xff, 1, 0x71, 0x72}, want: func(x, y uint64) uint64 { return uint64(uint32(x<<4) | uint32(y&0xff)) }},
		// y + (x << 3)
		{code: []byte{0x20, 1, 0x20, 0, 0x41, 3, 0x74, 0x6a}, want: func(x, y uint64) uint64 { return uint64(uint32(y) + uint32(x<<3)) }},
		// t = x << 8; ((t | (y & 0xff)) + t): the shift has another reader
		{locals: []byte{1, 1, 0x7f}, code: []byte{0x20, 0, 0x41, 8, 0x74, 0x22, 2, 0x20, 1, 0x41, 0xff, 1, 0x71, 0x72, 0x20, 2, 0x6a},
			want: func(x, y uint64) uint64 { return uint64(uint32(x<<8)|uint32(y&0xff)) + uint64(uint32(x<<8)) }},
		// (x & 0x1fc07f) | ((y << 7) & 0x3f80): disjoint without either
		// being below the other
		{code: []byte{0x20, 0, 0x41, 0xff, 0x80, 0xff, 0x00, 0x71, 0x20, 1, 0x41, 7, 0x74, 0x41, 0x80, 0xff, 0x00, 0x71, 0x72},
			want: func(x, y uint64) uint64 { return uint64(uint32(x&0x1fc07f) | uint32(y<<7)&0x3f80) }},
		// (x & 0x1fc0ff) | ((y << 7) & 0x3f80): bit 7 overlaps
		{code: []byte{0x20, 0, 0x41, 0xff, 0x81, 0xff, 0x00, 0x71, 0x20, 1, 0x41, 7, 0x74, 0x41, 0x80, 0xff, 0x00, 0x71, 0x72},
			want: func(x, y uint64) uint64 { return uint64(uint32(x&0x1fc0ff) | uint32(y<<7)&0x3f80) }},
		// (y << 7) & 0x3f81: the mask has a bit the shift clears
		{code: []byte{0x20, 1, 0x41, 7, 0x74, 0x41, 0x81, 0xff, 0x00, 0x71, 0x20, 0, 0x72},
			want: func(x, y uint64) uint64 { return uint64(uint32(y<<7)&0x3f81 | uint32(x)) }},
		// ((x & 0xff) & 0x1ff) ^ ((x & 0xff00) & 0xff): the first mask
		// changes nothing, the second clears everything
		{code: []byte{0x20, 0, 0x41, 0xff, 1, 0x71, 0x41, 0xff, 3, 0x71, 0x20, 0, 0x41, 0x80, 0xfe, 3, 0x71, 0x41, 0xff, 1, 0x71, 0x73},
			want: func(x, y uint64) uint64 { return x & 0xff }},
		// (x << 4) | (y & 0xf)
		{code: []byte{0x20, 0, 0x41, 4, 0x74, 0x20, 1, 0x41, 0x0f, 0x71, 0x72}, want: func(x, y uint64) uint64 { return uint64(uint32(x<<4) | uint32(y&0xf)) }},
		// ((y << 3) & 0x78) ^ (x & 7)
		{code: []byte{0x20, 1, 0x41, 3, 0x74, 0x41, 0xf8, 0x00, 0x71, 0x20, 0, 0x41, 7, 0x71, 0x73},
			want: func(x, y uint64) uint64 { return uint64(uint32(y<<3)&0x78 ^ uint32(x&7)) }},
		// ((y << 3) & 0x7c) | (x & 7): bit 2 overlaps
		{code: []byte{0x20, 1, 0x41, 3, 0x74, 0x41, 0xfc, 0x00, 0x71, 0x20, 0, 0x41, 7, 0x71, 0x72},
			want: func(x, y uint64) uint64 { return uint64(uint32(y<<3)&0x7c | uint32(x&7)) }},
		// x & (y << 5): the and folds the shift too
		{code: []byte{0x20, 0, 0x20, 1, 0x41, 5, 0x74, 0x71}, want: func(x, y uint64) uint64 { return uint64(uint32(x) & uint32(y<<5)) }},
		// (x << 8) ^ y: overlapping bits stay an xor
		{code: []byte{0x20, 0, 0x41, 8, 0x74, 0x20, 1, 0x73}, want: func(x, y uint64) uint64 { return uint64(uint32(x<<8) ^ uint32(y)) }},
		// y + (x << 9): too far to fold into an add
		{code: []byte{0x20, 1, 0x20, 0, 0x41, 9, 0x74, 0x6a}, want: func(x, y uint64) uint64 { return uint64(uint32(y) + uint32(x<<9)) }},
		// (x << 32) | (y & 0xffffffff), in i64
		{i64: true, code: []byte{0x20, 0, 0x42, 32, 0x86, 0x20, 1, 0x42, 0xff, 0xff, 0xff, 0xff, 0x0f, 0x83, 0x84}, want: func(x, y uint64) uint64 { return x<<32 | y&0xffffffff }},
	}
	types := [][]byte{{0x60, 2, 0x7f, 0x7f, 1, 0x7f}, {0x60, 2, 0x7e, 0x7e, 1, 0x7e}}
	var funcs, exports, code [][]byte
	for i, b := range bodies {
		ty := byte(0)
		if b.i64 {
			ty = 1
		}
		funcs = append(funcs, []byte{ty})
		name := fmt.Sprintf("f%d", i)
		exports = append(exports, append(append(uleb(uint64(len(name))), name...), 0, byte(i)))
		locals := b.locals
		if locals == nil {
			locals = []byte{0}
		}
		body := append(append(append([]byte{}, locals...), b.code...), 0x0b)
		code = append(code, append(uleb(uint64(len(body))), body...))
	}
	data := []byte{0, 0x41, 0, 0x0b, 0x80, 2}
	for i := range 256 {
		data = append(data, byte(i))
	}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, longSection(1, vector(types))...)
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
	values := []uint64{0, 1, 0x7f, 0x80, 0xff, 0x1234, 0xffff, 0x12345678, 0x80000000, 0xffffffff, 0x123456789abcdef0, ^uint64(0)}
	for i, b := range bodies {
		for _, x := range values {
			for _, y := range values {
				if !b.i64 {
					x, y = x&0xffffffff, y&0xffffffff
				}
				if i == 0 {
					y &= 0xff // an address in the data
				}
				got, err := in.Invoke(fmt.Sprintf("f%d", i), []uint64{x, y})
				if err != nil {
					t.Fatal(err)
				}
				g, want := got[0], b.want(x, y)
				if !b.i64 {
					g, want = g&0xffffffff, want&0xffffffff
				}
				if g != want {
					t.Errorf("f%d(%#x, %#x) = %#x, want %#x", i, x, y, g, want)
				}
			}
		}
	}
}
