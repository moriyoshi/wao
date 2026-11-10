package lower

import (
	"encoding/binary"
	"math/bits"
	"math/rand"
	"testing"

	"github.com/moriyoshi/wao/wasm"
)

// The SWAR forms carry between lanes unless every mask is right, which a few
// spec values can miss; this compares them with a plain lane-by-lane model on
// random vectors, biased toward lane boundary values.

type v16 [16]byte

func (v v16) lane(bits, i int) uint64 {
	var x uint64
	for b := 0; b < bits/8; b++ {
		x |= uint64(v[i*bits/8+b]) << (8 * b)
	}
	return x
}

func (v *v16) set(bits, i int, x uint64) {
	for b := 0; b < bits/8; b++ {
		v[i*bits/8+b] = byte(x >> (8 * b))
	}
}

func signed(x uint64, bits int) int64 { return int64(x<<(64-bits)) >> (64 - bits) }

func mask(bits int) uint64 {
	if bits == 64 {
		return ^uint64(0)
	}
	return 1<<bits - 1
}

func lanewise(bits int, a, b v16, fn func(x, y uint64) uint64) (out v16) {
	for i := 0; i < 128/bits; i++ {
		out.set(bits, i, fn(a.lane(bits, i), b.lane(bits, i))&mask(bits))
	}
	return out
}

func clampTo(x, lo, hi int64) uint64 { return uint64(max(lo, min(hi, x))) }

func boolLane(c bool) uint64 {
	if c {
		return ^uint64(0)
	}
	return 0
}

// binaryModels gives the reference for each binary operation.
func binaryModels() map[wasm.Opcode]func(a, b v16) v16 {
	m := map[wasm.Opcode]func(a, b v16) v16{}
	for g, bits := range []int{8, 16, 32, 64} {
		base := wasm.Opcode(0xfd60 + 0x20*g)
		bits := bits
		m[base+0x0e] = func(a, b v16) v16 { return lanewise(bits, a, b, func(x, y uint64) uint64 { return x + y }) }
		m[base+0x11] = func(a, b v16) v16 { return lanewise(bits, a, b, func(x, y uint64) uint64 { return x - y }) }
		if bits >= 16 {
			m[base+0x15] = func(a, b v16) v16 { return lanewise(bits, a, b, func(x, y uint64) uint64 { return x * y }) }
		}
		if bits <= 16 {
			lo, hi := int64(-1)<<(bits-1), int64(1)<<(bits-1)-1
			m[base+0x0f] = func(a, b v16) v16 {
				return lanewise(bits, a, b, func(x, y uint64) uint64 { return clampTo(signed(x, bits)+signed(y, bits), lo, hi) })
			}
			m[base+0x10] = func(a, b v16) v16 {
				return lanewise(bits, a, b, func(x, y uint64) uint64 { return clampTo(int64(x+y), 0, int64(mask(bits))) })
			}
			m[base+0x12] = func(a, b v16) v16 {
				return lanewise(bits, a, b, func(x, y uint64) uint64 { return clampTo(signed(x, bits)-signed(y, bits), lo, hi) })
			}
			m[base+0x13] = func(a, b v16) v16 {
				return lanewise(bits, a, b, func(x, y uint64) uint64 { return clampTo(int64(x)-int64(y), 0, int64(mask(bits))) })
			}
			m[base+0x1b] = func(a, b v16) v16 { return lanewise(bits, a, b, func(x, y uint64) uint64 { return (x + y + 1) / 2 }) }
			// narrow takes lanes twice as wide.
			wide := bits * 2
			narrow := func(a, b v16, lo, hi int64) (out v16) {
				for i := 0; i < 128/wide; i++ {
					out.set(bits, i, clampTo(signed(a.lane(wide, i), wide), lo, hi))
					out.set(bits, i+128/wide, clampTo(signed(b.lane(wide, i), wide), lo, hi))
				}
				return out
			}
			m[base+0x05] = func(a, b v16) v16 { return narrow(a, b, lo, hi) }
			m[base+0x06] = func(a, b v16) v16 { return narrow(a, b, 0, int64(mask(bits))) }
		}
	}
	for g, bits := range []int{8, 16, 32} {
		base := wasm.Opcode(0xfd60 + 0x20*g)
		bits := bits
		pick := func(less func(x, y uint64) bool, min bool) func(a, b v16) v16 {
			return func(a, b v16) v16 {
				return lanewise(bits, a, b, func(x, y uint64) uint64 {
					if less(x, y) == min {
						return x
					}
					return y
				})
			}
		}
		signedLess := func(x, y uint64) bool { return signed(x, bits) < signed(y, bits) }
		unsignedLess := func(x, y uint64) bool { return x < y }
		m[base+0x16] = pick(signedLess, true)
		m[base+0x17] = pick(unsignedLess, true)
		m[base+0x18] = pick(signedLess, false)
		m[base+0x19] = pick(unsignedLess, false)
	}
	// Integer comparisons for 8, 16 and 32 bits: eq, ne, lt_s, lt_u, gt_s,
	// gt_u, le_s, le_u, ge_s, ge_u.
	for g, bits := range []int{8, 16, 32} {
		bits := bits
		for n := 0; n < 10; n++ {
			n := n
			m[wasm.Opcode(0xfd23+10*g+n)] = func(a, b v16) v16 {
				return lanewise(bits, a, b, func(x, y uint64) uint64 {
					sx, sy := signed(x, bits), signed(y, bits)
					return boolLane([]bool{x == y, x != y, sx < sy, x < y, sx > sy, x > y, sx <= sy, x <= y, sx >= sy, x >= y}[n])
				})
			}
		}
	}
	return m
}

// unaryModels gives the reference for each unary operation.
func unaryModels() map[wasm.Opcode]func(a v16) v16 {
	m := map[wasm.Opcode]func(a v16) v16{}
	for g, bits := range []int{8, 16, 32, 64} {
		base := wasm.Opcode(0xfd60 + 0x20*g)
		bits := bits
		m[base+0x01] = func(a v16) v16 { return lanewise(bits, a, a, func(x, _ uint64) uint64 { return -x }) }
		m[base] = func(a v16) v16 {
			return lanewise(bits, a, a, func(x, _ uint64) uint64 {
				if signed(x, bits) < 0 {
					return -x
				}
				return x
			})
		}
		if bits >= 16 {
			// extend_low_s, extend_high_s, extend_low_u, extend_high_u.
			half := bits / 2
			for k := 0; k < 4; k++ {
				k := k
				m[base+0x07+wasm.Opcode(k)] = func(a v16) (out v16) {
					for i := 0; i < 128/bits; i++ {
						x := a.lane(half, i+(k%2)*128/bits)
						if k < 2 {
							x = uint64(signed(x, half))
						}
						out.set(bits, i, x&mask(bits))
					}
					return out
				}
			}
		}
	}
	m[0xfd62] = func(a v16) v16 {
		return lanewise(8, a, a, func(x, _ uint64) uint64 { return uint64(bits.OnesCount8(uint8(x))) })
	}
	return m
}

// shiftModel gives the reference for shift kind k (shl, shr_s, shr_u).
func shiftModel(bits, k int, a v16, n uint32) v16 {
	c := uint(n) % uint(bits)
	return lanewise(bits, a, a, func(x, _ uint64) uint64 {
		switch k {
		case 0:
			return x << c
		case 1:
			return uint64(signed(x, bits) >> c)
		}
		return x >> c
	})
}

// scalarModels gives the reference for all_true and bitmask.
func scalarModels() map[wasm.Opcode]func(a v16) uint32 {
	m := map[wasm.Opcode]func(a v16) uint32{}
	for g, bits := range []int{8, 16, 32, 64} {
		base := wasm.Opcode(0xfd60 + 0x20*g)
		bits := bits
		m[base+0x03] = func(a v16) uint32 {
			for i := 0; i < 128/bits; i++ {
				if a.lane(bits, i) == 0 {
					return 0
				}
			}
			return 1
		}
		m[base+0x04] = func(a v16) (r uint32) {
			for i := 0; i < 128/bits; i++ {
				r |= uint32(a.lane(bits, i)>>(bits-1)&1) << i
			}
			return r
		}
	}
	return m
}

// simdModule builds a module exporting function "f" with the given
// signature and body, which has one extra v128 local.
func simdModule(params, results []byte, body []byte) []byte {
	leb := func(n int) []byte {
		var out []byte
		for {
			b := byte(n & 0x7f)
			n >>= 7
			if n == 0 {
				return append(out, b)
			}
			out = append(out, b|0x80)
		}
	}
	vec := func(b []byte) []byte { return append(leb(len(b)), b...) }
	section := func(id byte, payload []byte) []byte { return append([]byte{id}, vec(payload)...) }
	fn := append([]byte{0x60}, vec(params)...)
	fn = append(fn, vec(results)...)
	code := append([]byte{1, 1, 0x7b}, body...)
	code = append(code, 0x0b)
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, section(1, append([]byte{1}, fn...))...)
	module = append(module, section(3, []byte{1, 0})...)
	module = append(module, section(7, []byte{1, 1, 'f', 0, 0})...)
	module = append(module, section(10, append([]byte{1}, vec(code)...))...)
	return module
}

func simdOp(op wasm.Opcode) []byte {
	return append([]byte{0xfd}, byteLEB(int(op&0xff))...)
}

func byteLEB(n int) []byte {
	if n < 0x80 {
		return []byte{byte(n)}
	}
	return []byte{byte(n&0x7f) | 0x80, byte(n >> 7)}
}

func randomVector(r *rand.Rand) (v v16) {
	for i := range v {
		switch r.Intn(4) {
		case 0:
			v[i] = 0
		case 1:
			v[i] = 0xff
		case 2:
			v[i] = byte(0x7f + r.Intn(3))
		default:
			v[i] = byte(r.Intn(256))
		}
	}
	return v
}

func vectorWords(v v16) []uint64 {
	return []uint64{binary.LittleEndian.Uint64(v[:8]), binary.LittleEndian.Uint64(v[8:])}
}

func fromWords(w []uint64) (v v16) {
	binary.LittleEndian.PutUint64(v[:8], w[0])
	binary.LittleEndian.PutUint64(v[8:], w[1])
	return v
}

func TestSIMDAgainstModel(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	w := newWorld(t, "", Options{})
	instance := func(t *testing.T, module []byte) func(args ...uint64) []uint64 {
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
		in, err := w.store.Instantiate(image.Desc, mapCode(t, image.Text), w)
		if err != nil {
			t.Fatal(err)
		}
		return func(args ...uint64) []uint64 {
			out, err := in.Invoke("f", args)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
	}
	const rounds = 300
	vv := []byte{0x7b, 0x7b}
	for op, model := range binaryModels() {
		body := append([]byte{0x20, 0, 0x20, 1}, simdOp(op)...)
		call := instance(t, simdModule(vv, []byte{0x7b}, body))
		for range rounds {
			a, b := randomVector(r), randomVector(r)
			if got, want := fromWords(call(append(vectorWords(a), vectorWords(b)...)...)), model(a, b); got != want {
				t.Fatalf("%#x(%x, %x) = %x, want %x", int(op), a, b, got, want)
			}
		}
	}
	for op, model := range unaryModels() {
		call := instance(t, simdModule([]byte{0x7b}, []byte{0x7b}, append([]byte{0x20, 0}, simdOp(op)...)))
		for range rounds {
			a := randomVector(r)
			if got, want := fromWords(call(vectorWords(a)...)), model(a); got != want {
				t.Fatalf("%#x(%x) = %x, want %x", int(op), a, got, want)
			}
		}
	}
	for op, model := range scalarModels() {
		call := instance(t, simdModule([]byte{0x7b}, []byte{0x7f}, append([]byte{0x20, 0}, simdOp(op)...)))
		for range rounds {
			a := randomVector(r)
			if got, want := uint32(call(vectorWords(a)...)[0]), model(a); got != want {
				t.Fatalf("%#x(%x) = %#x, want %#x", int(op), a, got, want)
			}
		}
	}
	for g, bits := range []int{8, 16, 32, 64} {
		for k := 0; k < 3; k++ {
			op := wasm.Opcode(0xfd6b + 0x20*g + k)
			call := instance(t, simdModule([]byte{0x7b, 0x7f}, []byte{0x7b}, append([]byte{0x20, 0, 0x20, 1}, simdOp(op)...)))
			for range rounds {
				a, n := randomVector(r), r.Uint32()
				if r.Intn(2) == 0 {
					n %= 70
				}
				if got, want := fromWords(call(append(vectorWords(a), uint64(n))...)), shiftModel(bits, k, a, n); got != want {
					t.Fatalf("%#x(%x, %d) = %x, want %x", int(op), a, n, got, want)
				}
			}
		}
	}
	// Multiplying by a local that only holds splats takes the scalar product.
	for g, bits := range []int{16, 32} {
		splat := wasm.Opcode(0xfd10 + g)
		mul := wasm.Opcode(0xfd95 + 0x20*g)
		body := append([]byte{0x20, 1}, simdOp(splat)...)
		body = append(body, 0x21, 2, 0x20, 0, 0x20, 2)
		body = append(body, simdOp(mul)...)
		call := instance(t, simdModule([]byte{0x7b, 0x7f}, []byte{0x7b}, body))
		for range rounds {
			a, c := randomVector(r), r.Uint32()
			var b v16
			for i := 0; i < 128/bits; i++ {
				b.set(bits, i, uint64(c)&mask(bits))
			}
			want := lanewise(bits, a, b, func(x, y uint64) uint64 { return x * y })
			if got := fromWords(call(append(vectorWords(a), uint64(c))...)); got != want {
				t.Fatalf("i%dx%d.mul(%x, splat %#x) = %x, want %x", bits, 128/bits, a, c, got, want)
			}
		}
	}
}
