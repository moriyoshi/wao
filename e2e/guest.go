// Package e2e tests wao end to end: real Wasm, real go toolchain, real binaries.
package e2e

import (
	"encoding/binary"
	"math"
)

func float64Bits(f float64) uint64 { return math.Float64bits(f) }

// asm assembles Wasm by hand, because no text-format tool is available here.
type asm struct{ b []byte }

func (a *asm) raw(bytes ...byte) *asm { a.b = append(a.b, bytes...); return a }

func uleb(b []byte, v uint64) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v == 0 {
			return append(b, c)
		}
		b = append(b, c|0x80)
	}
}

func sleb(b []byte, v int64) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if (v == 0 && c&0x40 == 0) || (v == -1 && c&0x40 != 0) {
			return append(b, c)
		}
		b = append(b, c|0x80)
	}
}

func (a *asm) get(i uint64) *asm      { a.b = uleb(append(a.b, 0x20), i); return a }
func (a *asm) set(i uint64) *asm      { a.b = uleb(append(a.b, 0x21), i); return a }
func (a *asm) call(i uint64) *asm     { a.b = uleb(append(a.b, 0x10), i); return a }
func (a *asm) br(depth uint64) *asm   { a.b = uleb(append(a.b, 0x0c), depth); return a }
func (a *asm) brIf(depth uint64) *asm { a.b = uleb(append(a.b, 0x0d), depth); return a }
func (a *asm) i32(v int64) *asm       { a.b = sleb(append(a.b, 0x41), v); return a }
func (a *asm) i64(v int64) *asm       { a.b = sleb(append(a.b, 0x42), v); return a }
func (a *asm) f64(bits uint64) *asm {
	a.b = binary.LittleEndian.AppendUint64(append(a.b, 0x44), bits)
	return a
}

const (
	opEnd, opElse, opBlock, opLoop, opIf                      = 0x0b, 0x05, 0x02, 0x03, 0x04
	opUnreachable                                             = 0x00
	opI64Eqz, opI64LtU, opI64Add, opI64Sub, opI64Mul          = 0x50, 0x54, 0x7c, 0x7d, 0x7e
	opI64And, opI64Shl, opI32Wrap, opI64Load, opI64Store      = 0x83, 0x86, 0xa7, 0x29, 0x37
	opF64Add, opF64Mul, opGlobalGet, opGlobalSet              = 0xa0, 0xa2, 0x23, 0x24
	opMemoryGrow, opCallIndirect                              = 0x40, 0x11
	void, resultI64                                           = 0x40, 0x7e
	typeI64, typeI32, typeF64                            byte = 0x7e, 0x7f, 0x7c
)

func section(out []byte, id byte, payload []byte) []byte {
	return append(uleb(append(out, id), uint64(len(payload))), payload...)
}

func name(b []byte, s string) []byte { return append(uleb(b, uint64(len(s))), s...) }

type guestFunc struct {
	name   string
	typ    uint64
	locals []byte // run of (count, type) pairs, already encoded
	code   func(a *asm)
}

func addr(a *asm) { a.get(0).i64(0xfff).raw(opI64And).i64(3).raw(opI64Shl, opI32Wrap) }

// GuestModule returns the stress guest. The import count fixes the function
// indices used below: imports are 0-5, and defined functions start at 6.
func GuestModule() []byte {
	const imports = 6
	const fnFib, fnFibIndirect, fnRecur, fnTrapDeep, fnMulti = 8, 9, 10, 11, 23
	funcs := []guestFunc{
		{name: "add", typ: 1, code: func(a *asm) { a.get(0).get(1).raw(opI64Add) }},
		{name: "spin", typ: 0, locals: []byte{1, 1, typeI64}, code: func(a *asm) {
			a.i64(7).set(1).raw(opBlock, void, opLoop, void).get(0).raw(opI64Eqz).brIf(1)
			a.get(1).i64(31).raw(opI64Mul).get(0).raw(opI64Add).set(1)
			a.get(0).i64(1).raw(opI64Sub).set(0).br(0).raw(opEnd, opEnd).get(1)
		}},
		{name: "fib", typ: 0, code: func(a *asm) {
			a.get(0).i64(2).raw(opI64LtU, opIf, resultI64).get(0).raw(opElse)
			a.get(0).i64(1).raw(opI64Sub).call(fnFib).get(0).i64(2).raw(opI64Sub).call(fnFib).raw(opI64Add, opEnd)
		}},
		{name: "fibi", typ: 0, code: func(a *asm) {
			a.get(0).i64(2).raw(opI64LtU, opIf, resultI64).get(0).raw(opElse)
			a.get(0).i64(1).raw(opI64Sub).i32(0).raw(opCallIndirect, 0, 0)
			a.get(0).i64(2).raw(opI64Sub).i32(0).raw(opCallIndirect, 0, 0).raw(opI64Add, opEnd)
		}},
		{name: "recur", typ: 0, code: func(a *asm) {
			a.get(0).raw(opI64Eqz, opIf, resultI64).i64(0).raw(opElse)
			a.get(0).i64(1).raw(opI64Sub).call(fnRecur).i64(1).raw(opI64Add, opEnd)
		}},
		{name: "trapdeep", typ: 0, code: func(a *asm) {
			a.get(0).raw(opI64Eqz, opIf, void, opUnreachable, opEnd)
			a.get(0).i64(1).raw(opI64Sub).call(fnTrapDeep).i64(1).raw(opI64Add)
		}},
		{name: "memsum", typ: 0, locals: []byte{1, 1, typeI64}, code: func(a *asm) {
			a.raw(opBlock, void, opLoop, void).get(0).raw(opI64Eqz).brIf(1)
			addr(a)
			a.get(1).get(0).raw(opI64Add, opI64Store, 3, 0).get(1)
			addr(a)
			a.raw(opI64Load, 3, 0, opI64Add).set(1)
			a.get(0).i64(1).raw(opI64Sub).set(0).br(0).raw(opEnd, opEnd).get(1)
		}},
		{name: "oob", typ: 0, code: func(a *asm) { a.i32(-8).raw(opI64Load, 3, 0) }},
		{name: "grow_memory", typ: 4, code: func(a *asm) { a.get(0).raw(opMemoryGrow, 0) }},
		{name: "hold", typ: 0, locals: []byte{1, 12, typeI64}, code: func(a *asm) {
			for i := uint64(0); i < 12; i++ {
				a.get(0).i64(int64(i+1) * 0x101).raw(opI64Add).set(i + 1)
			}
			a.get(0).call(0)
			for i := uint64(0); i < 12; i++ {
				a.i64(3).raw(opI64Mul).get(i + 1).raw(opI64Add)
			}
		}},
		{name: "holdf", typ: 3, locals: []byte{1, 12, typeF64}, code: func(a *asm) {
			for i := uint64(0); i < 12; i++ {
				a.get(0).f64(float64Bits(1.5 + float64(i)*2)).raw(opF64Add).set(i + 1)
			}
			a.get(0).call(5)
			for i := uint64(0); i < 12; i++ {
				a.f64(float64Bits(2)).raw(opF64Mul).get(i + 1).raw(opF64Add)
			}
		}},
		{name: "double_w", typ: 0, code: func(a *asm) { a.get(0).call(0).i64(1).raw(opI64Add) }},
		{name: "nested_w", typ: 0, code: func(a *asm) { a.get(0).call(1).i64(1).raw(opI64Add) }},
		{name: "grow_w", typ: 0, code: func(a *asm) { a.get(0).call(2).i64(1).raw(opI64Add) }},
		{name: "fail_w", typ: 0, code: func(a *asm) { a.get(0).call(3) }},
		{name: "boom_w", typ: 2, code: func(a *asm) { a.call(4) }},
		{name: "many", typ: 5, code: func(a *asm) {
			a.i64(0)
			for i := uint64(0); i < 10; i++ {
				a.get(i).i64(int64(i+1)).raw(opI64Mul, opI64Add)
			}
		}},
		{name: "multi", typ: 6, code: func(a *asm) { a.get(0).i64(1).raw(opI64Add).get(0).i64(2).raw(opI64Add) }},
		{name: "multi_w", typ: 0, code: func(a *asm) { a.get(0).call(fnMulti).raw(opI64Mul) }},
		{name: "bump", typ: 0, code: func(a *asm) {
			a.raw(opGlobalGet, 0).get(0).raw(opI64Add, opGlobalSet, 0, opGlobalGet, 0)
		}},
		{name: "dataload", typ: 0, code: func(a *asm) { a.i32(16).raw(opI64Load, 3, 0) }},
	}
	_ = fnFibIndirect

	out := []byte("\x00asm\x01\x00\x00\x00")
	i64 := []byte{typeI64}
	many := make([]byte, 10)
	for i := range many {
		many[i] = typeI64
	}
	signature := func(b []byte, params, results []byte) []byte {
		b = append(b, 0x60)
		b = append(uleb(b, uint64(len(params))), params...)
		return append(uleb(b, uint64(len(results))), results...)
	}
	types := []byte{7}
	types = signature(types, i64, i64)
	types = signature(types, []byte{typeI64, typeI64}, i64)
	types = signature(types, nil, nil)
	types = signature(types, []byte{typeF64}, []byte{typeF64})
	types = signature(types, []byte{typeI32}, []byte{typeI32})
	types = signature(types, many, i64)
	types = signature(types, i64, []byte{typeI64, typeI64})
	out = section(out, 1, types)

	imported := []byte{imports}
	for _, im := range []struct {
		field string
		typ   byte
	}{{"double", 0}, {"nested", 0}, {"grow", 0}, {"fail", 0}, {"boom", 2}, {"doublef", 3}} {
		imported = name(imported, "env")
		imported = name(imported, im.field)
		imported = append(imported, 0, im.typ)
	}
	out = section(out, 2, imported)

	declared := uleb(nil, uint64(len(funcs)))
	for _, f := range funcs {
		declared = uleb(declared, f.typ)
	}
	out = section(out, 3, declared)
	out = section(out, 4, []byte{1, 0x70, 0, 1})                // table: funcref, min 1
	out = section(out, 5, []byte{1, 1, 1, 100})                 // memory: 1 page, max 100
	out = section(out, 6, []byte{1, typeI64, 1, 0x42, 0, 0x0b}) // mutable i64 global

	exports := uleb(nil, uint64(len(funcs)+3))
	for i, f := range funcs {
		exports = name(exports, f.name)
		exports = uleb(append(exports, 0), uint64(i+imports))
	}
	exports = name(exports, "memory")
	exports = append(exports, 2, 0)
	exports = name(exports, "table")
	exports = append(exports, 1, 0)
	exports = name(exports, "counter")
	exports = append(exports, 3, 0)
	out = section(out, 7, exports)

	out = section(out, 9, []byte{1, 0, 0x41, 0, 0x0b, 1, fnFibIndirect}) // table[0] = fibi

	code := uleb(nil, uint64(len(funcs)))
	for _, f := range funcs {
		var body []byte
		if f.locals == nil {
			body = []byte{0}
		} else {
			body = append(body, f.locals...)
		}
		a := &asm{}
		f.code(a)
		a.raw(opEnd)
		body = append(body, a.b...)
		code = append(uleb(code, uint64(len(body))), body...)
	}
	out = section(out, 10, code)
	out = section(out, 11, append([]byte{1, 0, 0x41, 16, 0x0b, 8}, "wao!wao!"...))
	return out
}
