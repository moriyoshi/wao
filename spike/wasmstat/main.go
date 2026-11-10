// wasmstat measures Wasm modules against the limits nyanjit imposes per
// function, and summarises the import surface and features they use.
package main

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
)

const (
	predicateLimit = 16384
	spillWordLimit = 4096
)

type reader struct {
	b []byte
	p int
}

var errTruncated = errors.New("truncated module")

func (r *reader) byte() byte {
	if r.p >= len(r.b) {
		panic(errTruncated)
	}
	r.p++
	return r.b[r.p-1]
}

func (r *reader) skip(n int) {
	if n < 0 || r.p+n > len(r.b) {
		panic(errTruncated)
	}
	r.p += n
}

func (r *reader) u32() int {
	shift, v := 0, uint64(0)
	for {
		c := r.byte()
		if shift < 64 {
			v |= uint64(c&0x7f) << shift
		}
		shift += 7
		if c&0x80 == 0 {
			return int(v)
		}
	}
}

func (r *reader) name() string {
	n := r.u32()
	at := r.p
	r.skip(n)
	return string(r.b[at:r.p])
}

func (r *reader) memarg() {
	if align := r.u32(); align&0x40 != 0 {
		r.u32()
	}
	r.u32()
}

type function struct {
	index, locals, ops, size                          int
	branches, memory, divisions, indirect, loops      int
	simd, atomics, bulk, exceptions, tailCalls, calls int
}

// checked estimates predicates once wao's checks are added: linear-memory
// bounds, divide guards, indirect-call table and signature tests, and polling
// at loops and function entry, plus the entry stack check.
func (f *function) checked() int {
	return f.branches + f.memory + 2*f.divisions + 2*f.indirect + f.loops + 2
}

func (r *reader) body(f *function, end int) {
	for r.p < end {
		op := r.byte()
		f.ops++
		switch {
		case op == 0x02 || op == 0x03 || op == 0x04 || op == 0x06:
			r.u32() // A block type reads as a LEB of at most 33 bits.
			if op == 0x03 {
				f.loops++
			}
			if op == 0x04 {
				f.branches++
			}
			if op == 0x06 {
				f.exceptions++
			}
		case op == 0x0c:
			r.u32()
		case op == 0x0d:
			r.u32()
			f.branches++
		case op == 0x0e:
			n := r.u32()
			for i := 0; i <= n; i++ {
				r.u32()
			}
			f.branches += n + 1
		case op == 0x10:
			r.u32()
			f.calls++
		case op == 0x11:
			r.u32()
			r.u32()
			f.indirect++
		case op == 0x12:
			r.u32()
			f.tailCalls++
		case op == 0x13:
			r.u32()
			r.u32()
			f.tailCalls++
			f.indirect++
		case op == 0x07 || op == 0x08 || op == 0x09 || op == 0x18:
			r.u32()
			f.exceptions++
		case op == 0x19:
			f.exceptions++
		case op == 0x1f:
			r.u32()
			n := r.u32()
			for i := 0; i < n; i++ {
				kind := r.byte()
				if kind < 2 {
					r.u32()
				}
				r.u32()
			}
			f.exceptions++
		case op == 0x1c:
			n := r.u32()
			r.skip(n)
		case op >= 0x20 && op <= 0x26:
			r.u32()
		case op >= 0x28 && op <= 0x3e:
			r.memarg()
			f.memory++
		case op == 0x3f || op == 0x40:
			r.byte()
		case op == 0x41 || op == 0x42:
			r.u32()
		case op == 0x43:
			r.skip(4)
		case op == 0x44:
			r.skip(8)
		case op == 0x6d || op == 0x6e || op == 0x6f || op == 0x70 || op == 0x7f || op == 0x80 || op == 0x81 || op == 0x82:
			f.divisions++
		case op == 0xd0:
			r.byte()
		case op == 0xd2:
			r.u32()
		case op == 0xfc:
			r.prefixFC(f)
		case op == 0xfd:
			r.prefixFD(f)
		case op == 0xfe:
			r.prefixFE(f)
		case op == 0x05 || op == 0x0b || op == 0x0f || op == 0x00 || op == 0x01 || op == 0x1a || op == 0x1b || op == 0xd1 || (op >= 0x45 && op <= 0xc4):
		default:
			panic(fmt.Errorf("unknown opcode %#x at %#x", op, r.p-1))
		}
	}
}

func (r *reader) prefixFC(f *function) {
	sub := r.u32()
	switch {
	case sub <= 7:
	case sub == 8:
		r.u32()
		r.byte()
		f.bulk++
	case sub == 9 || sub == 13 || sub >= 15 && sub <= 17:
		r.u32()
	case sub == 10:
		r.skip(2)
		f.bulk++
	case sub == 11:
		r.skip(1)
		f.bulk++
	case sub == 12 || sub == 14:
		r.u32()
		r.u32()
	default:
		panic(fmt.Errorf("unknown 0xfc op %d", sub))
	}
}

func (r *reader) prefixFD(f *function) {
	sub := r.u32()
	f.simd++
	switch {
	case sub <= 11 || sub == 92 || sub == 93:
		r.memarg()
		f.memory++
	case sub == 12 || sub == 13:
		r.skip(16)
	case sub >= 21 && sub <= 34:
		r.skip(1)
	case sub >= 84 && sub <= 91:
		r.memarg()
		r.skip(1)
		f.memory++
	}
}

func (r *reader) prefixFE(f *function) {
	sub := r.u32()
	f.atomics++
	if sub == 3 {
		r.skip(1)
		return
	}
	r.memarg()
	f.memory++
}

type module struct {
	imports       []string
	importedFuncs int
	types         []int
	funcTypes     []int
	funcs         []function
	memories      int
	customs       []string
}

func parse(data []byte) (m *module, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%v", p)
		}
	}()
	r := &reader{b: data}
	if len(data) < 8 || string(data[:4]) != "\x00asm" {
		return nil, errors.New("not a Wasm module")
	}
	r.p = 8
	m = &module{}
	for r.p < len(r.b) {
		id := r.byte()
		size := r.u32()
		end := r.p + size
		switch id {
		case 0:
			m.customs = append(m.customs, r.name())
		case 1:
			m.parseTypes(r)
		case 2:
			m.parseImports(r)
		case 3:
			for n := r.u32(); n > 0; n-- {
				m.funcTypes = append(m.funcTypes, r.u32())
			}
		case 10:
			for i, n := 0, r.u32(); i < n; i++ {
				m.funcs = append(m.funcs, m.parseFunction(r, i))
			}
		}
		r.p = end
	}
	return m, nil
}

func (m *module) parseTypes(r *reader) {
	for n := r.u32(); n > 0; n-- {
		if form := r.byte(); form != 0x60 {
			panic(fmt.Errorf("unsupported type form %#x", form))
		}
		params := r.u32()
		r.skip(params)
		results := r.u32()
		r.skip(results)
		m.types = append(m.types, params)
	}
}

func (m *module) parseImports(r *reader) {
	for n := r.u32(); n > 0; n-- {
		name := r.name() + "." + r.name()
		switch kind := r.byte(); kind {
		case 0:
			r.u32()
			m.importedFuncs++
			m.imports = append(m.imports, name)
		case 1:
			r.byte()
			if r.byte()&1 != 0 {
				r.u32()
				r.u32()
			} else {
				r.u32()
			}
		case 2:
			if r.byte()&1 != 0 {
				r.u32()
				r.u32()
			} else {
				r.u32()
			}
			m.memories++
		case 3:
			r.skip(2)
		}
	}
}

func (m *module) parseFunction(r *reader, i int) function {
	f := function{index: i}
	size := r.u32()
	end := r.p + size
	f.size = size
	f.locals = m.types[m.funcTypes[i]]
	for n := r.u32(); n > 0; n-- {
		f.locals += r.u32()
		r.byte()
	}
	r.body(&f, end)
	return f
}

func percentile(sorted []int, p float64) int { return sorted[int(float64(len(sorted)-1)*p)] }

func importGroup(name string) string {
	mod, field, _ := strings.Cut(name, ".")
	switch {
	case mod != "env":
		return mod
	case strings.HasPrefix(field, "invoke_"):
		return "env.invoke_*"
	case strings.HasPrefix(field, "__syscall_"):
		return "env.__syscall_*"
	case strings.HasPrefix(field, "__cxa_") || strings.HasPrefix(field, "__resumeException"):
		return "env.__cxa_*"
	case strings.Contains(field, "emscripten") || strings.HasPrefix(field, "_"):
		return "env.emscripten/runtime"
	}
	return "env.other"
}

func report(path string, m *module) {
	branches, checked, locals := []int{}, []int{}, []int{}
	var overBranches, overChecked, overLocals, simd, atomics, bulk, exceptions, tail, ops, simdFuncs int
	worst := m.funcs[0]
	for i := range m.funcs {
		f := &m.funcs[i]
		branches = append(branches, f.branches)
		checked = append(checked, f.checked())
		locals = append(locals, f.locals)
		if f.branches > predicateLimit {
			overBranches++
		}
		if f.checked() > predicateLimit {
			overChecked++
		}
		if f.locals > spillWordLimit {
			overLocals++
		}
		if f.checked() > worst.checked() {
			worst = *f
		}
		simd += f.simd
		atomics += f.atomics
		bulk += f.bulk
		exceptions += f.exceptions
		tail += f.tailCalls
		ops += f.ops
		if f.simd > 0 {
			simdFuncs++
		}
	}
	sort.Ints(branches)
	sort.Ints(checked)
	sort.Ints(locals)
	fmt.Printf("%s\n  functions %d, ops %d, imported functions %d\n", path, len(m.funcs), ops, m.importedFuncs)
	fmt.Printf("  branches p50/p99/max: %d/%d/%d; over %d: %d\n", percentile(branches, .5), percentile(branches, .99), branches[len(branches)-1], predicateLimit, overBranches)
	fmt.Printf("  with checks p50/p99/max: %d/%d/%d; over %d: %d\n", percentile(checked, .5), percentile(checked, .99), checked[len(checked)-1], predicateLimit, overChecked)
	fmt.Printf("  locals p50/p99/max: %d/%d/%d; over %d: %d\n", percentile(locals, .5), percentile(locals, .99), locals[len(locals)-1], spillWordLimit, overLocals)
	fmt.Printf("  worst fn #%d: %d bytes, %d ops, %d branches, %d memory, %d loops, %d locals\n", worst.index+m.importedFuncs, worst.size, worst.ops, worst.branches, worst.memory, worst.loops, worst.locals)
	fmt.Printf("  features: simd %d (in %d fns), atomics %d, bulk %d, exceptions %d, tail calls %d; linking section: %v\n", simd, simdFuncs, atomics, bulk, exceptions, tail, contains(m.customs, "linking"))
	groups := map[string]int{}
	for _, name := range m.imports {
		groups[importGroup(name)]++
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Printf("  imports:")
	for _, k := range keys {
		fmt.Printf(" %s=%d", k, groups[k])
	}
	fmt.Println()
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func main() {
	status := 0
	for _, path := range os.Args[1:] {
		data, err := os.ReadFile(path)
		if err == nil {
			var m *module
			if m, err = parse(data); err == nil {
				report(path, m)
				continue
			}
		}
		fmt.Printf("%s: %v\n", path, err)
		status = 1
	}
	os.Exit(status)
}
