package lower

import (
	"fmt"
	"math"
	"math/rand"
	"testing"

	"github.com/moriyoshi/wao/wasm"
)

// compareOp is a Wasm comparison and what it computes on operand bit patterns.
type compareOp struct {
	name   string
	code   byte
	t      byte // operand type: 0x7f i32, 0x7e i64, 0x7d f32, 0x7c f64
	result func(a, b uint64) bool
}

var compareOps = []compareOp{
	{"i32.eq", 0x46, 0x7f, func(a, b uint64) bool { return uint32(a) == uint32(b) }},
	{"i32.ne", 0x47, 0x7f, func(a, b uint64) bool { return uint32(a) != uint32(b) }},
	{"i32.lt_s", 0x48, 0x7f, func(a, b uint64) bool { return int32(a) < int32(b) }},
	{"i32.lt_u", 0x49, 0x7f, func(a, b uint64) bool { return uint32(a) < uint32(b) }},
	{"i32.gt_s", 0x4a, 0x7f, func(a, b uint64) bool { return int32(a) > int32(b) }},
	{"i32.le_u", 0x4d, 0x7f, func(a, b uint64) bool { return uint32(a) <= uint32(b) }},
	{"i32.ge_s", 0x4e, 0x7f, func(a, b uint64) bool { return int32(a) >= int32(b) }},
	{"i64.lt_s", 0x53, 0x7e, func(a, b uint64) bool { return int64(a) < int64(b) }},
	{"i64.gt_u", 0x56, 0x7e, func(a, b uint64) bool { return a > b }},
	{"i64.eq", 0x51, 0x7e, func(a, b uint64) bool { return a == b }},
	{"f32.eq", 0x5b, 0x7d, func(a, b uint64) bool { return f32(a) == f32(b) }},
	{"f32.ne", 0x5c, 0x7d, func(a, b uint64) bool { return f32(a) != f32(b) }},
	{"f32.lt", 0x5d, 0x7d, func(a, b uint64) bool { return f32(a) < f32(b) }},
	{"f32.ge", 0x60, 0x7d, func(a, b uint64) bool { return f32(a) >= f32(b) }},
	{"f64.gt", 0x64, 0x7c, func(a, b uint64) bool { return f64(a) > f64(b) }},
	{"f64.le", 0x65, 0x7c, func(a, b uint64) bool { return f64(a) <= f64(b) }},
	{"f64.ne", 0x62, 0x7c, func(a, b uint64) bool { return f64(a) != f64(b) }},
}

func f32(v uint64) float32 { return math.Float32frombits(uint32(v)) }
func f64(v uint64) float64 { return math.Float64frombits(v) }

// operands returns the edge values compared for an operand type.
func operands(t byte) []uint64 {
	switch t {
	case 0x7f:
		return []uint64{0, 1, 2, 0x7fffffff, 0x80000000, 0xffffffff, 4096}
	case 0x7e:
		return []uint64{0, 1, 1 << 32, math.MaxInt64, 1 << 63, math.MaxUint64}
	case 0x7d:
		var out []uint64
		for _, v := range []float32{0, float32(math.Copysign(0, -1)), 1, -1, 2.5, float32(math.Inf(1)), float32(math.Inf(-1)), float32(math.NaN())} {
			out = append(out, uint64(math.Float32bits(v)))
		}
		return out
	}
	var out []uint64
	for _, v := range []float64{0, math.Copysign(0, -1), 1, -1, 2.5, math.Inf(1), math.Inf(-1), math.NaN()} {
		out = append(out, math.Float64bits(v))
	}
	return out
}

func uleb(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v == 0 {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

func sleb(v int64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v == 0 && b&0x40 == 0 || v == -1 && b&0x40 != 0 {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

func vector(items [][]byte) []byte {
	out := uleb(uint64(len(items)))
	for _, item := range items {
		out = append(out, item...)
	}
	return out
}

func longSection(id byte, payload []byte) []byte {
	return append(append([]byte{id}, uleb(uint64(len(payload)))...), payload...)
}

// compareCase is one exported function: a condition over its parameters,
// returned as an i32 directly, through if, or through br_if.
type compareCase struct {
	name   string
	params []byte
	cond   []byte
	model  func(args []uint64) bool
}

// condition builds left (and|or) right, or left alone when logic is 0, then
// eqz when negate is set.
func condition(left, right compareOp, logic byte, negate bool, rhs *uint64) compareCase {
	c := compareCase{params: []byte{left.t, left.t}}
	c.cond = []byte{0x20, 0, 0x20, 1, left.code}
	if rhs != nil {
		// The right operand is a constant: a different path in lowering.
		c.params = c.params[:1]
		k := *rhs
		if left.t == 0x7f {
			c.cond = append([]byte{0x20, 0, 0x41}, append(sleb(int64(int32(k))), left.code)...)
		} else {
			c.cond = append([]byte{0x20, 0, 0x42}, append(sleb(int64(k)), left.code)...)
		}
	}
	n := len(c.params)
	c.name = left.name
	if logic != 0 {
		c.params = append(c.params, right.t, right.t)
		c.cond = append(c.cond, 0x20, byte(n), 0x20, byte(n+1), right.code, logic)
		c.name += map[byte]string{0x71: "&", 0x72: "|"}[logic] + right.name
	}
	if negate {
		c.cond = append(c.cond, 0x45)
		c.name = "!" + c.name
	}
	c.model = func(args []uint64) bool {
		b := uint64(0)
		if rhs != nil {
			b = *rhs
		} else {
			b = args[1]
		}
		r := left.result(args[0], b)
		if logic == 0x71 {
			r = r && right.result(args[n], args[n+1])
		} else if logic == 0x72 {
			r = r || right.result(args[n], args[n+1])
		}
		return r != negate
	}
	return c
}

// TestComparisons checks pending comparisons, alone, with constants, joined by
// i32.and and i32.or and negated by i32.eqz, as values and as branch
// conditions, against a model, including NaN and the signed and unsigned edges.
func TestComparisons(t *testing.T) {
	var cases []compareCase
	for _, l := range compareOps {
		for _, negate := range []bool{false, true} {
			cases = append(cases, condition(l, l, 0, negate, nil))
			if l.t == 0x7f || l.t == 0x7e {
				for _, k := range operands(l.t) {
					cases = append(cases, condition(l, l, 0, negate, &k))
				}
			}
			for _, r := range compareOps {
				for _, logic := range []byte{0x71, 0x72} {
					cases = append(cases, condition(l, r, logic, negate, nil))
				}
			}
		}
	}

	// Each case becomes three functions: value, if and br_if.
	var types, funcs, exports, bodies [][]byte
	typeIndex := map[string]int{}
	for i, c := range cases {
		sig := string(c.params)
		ti, ok := typeIndex[sig]
		if !ok {
			ti = len(types)
			typeIndex[sig] = ti
			types = append(types, append(append([]byte{0x60}, vector(byteItems(c.params))...), 1, 0x7f))
		}
		forms := [][]byte{
			append(append([]byte{0}, c.cond...), 0x0b),
			append(append([]byte{0}, c.cond...), 0x04, 0x7f, 0x41, 1, 0x05, 0x41, 0, 0x0b, 0x0b),
			append(append([]byte{0, 0x02, 0x7f, 0x41, 1}, c.cond...), 0x0d, 0, 0x1a, 0x41, 0, 0x0b, 0x0b),
		}
		for form, body := range forms {
			index := 3*i + form
			funcs = append(funcs, uleb(uint64(ti)))
			name := fmt.Sprintf("f%d", index)
			exports = append(exports, append(append(uleb(uint64(len(name))), name...), append([]byte{0}, uleb(uint64(index))...)...))
			bodies = append(bodies, append(uleb(uint64(len(body))), body...))
		}
	}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, longSection(1, vector(types))...)
	module = append(module, longSection(3, vector(funcs))...)
	module = append(module, longSection(7, vector(exports))...)
	module = append(module, longSection(10, vector(bodies))...)
	m, err := wasm.Decode(module)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}

	for name, opt := range map[string]Options{"vars": {}, "ssa": {ssaLocals: true}, "memory": {demote: 1}} {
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
			rng := rand.New(rand.NewSource(1))
			failures := 0
			for i, c := range cases {
				for trial := 0; trial < 24; trial++ {
					args := make([]uint64, len(c.params))
					for j, p := range c.params {
						values := operands(p)
						args[j] = values[rng.Intn(len(values))]
					}
					want := uint64(0)
					if c.model(args) {
						want = 1
					}
					for form, formName := range []string{"value", "if", "br_if"} {
						got, err := in.Invoke(fmt.Sprintf("f%d", 3*i+form), args)
						if err != nil {
							t.Fatal(err)
						}
						if uint32(got[0]) != uint32(want) {
							t.Errorf("%s (%s) %#x = %d, want %d", c.name, formName, args, got[0], want)
							if failures++; failures > 20 {
								t.FailNow()
							}
						}
					}
				}
			}
		})
	}
}

func byteItems(bs []byte) [][]byte {
	out := make([][]byte, len(bs))
	for i, b := range bs {
		out[i] = []byte{b}
	}
	return out
}
