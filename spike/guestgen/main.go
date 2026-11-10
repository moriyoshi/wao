// guestgen builds the Phase 0 guest: hand-written nyanjit programs shaped like
// lowered Wasm functions, written out as a relocation-free .syso.
package main

import (
	"debug/elf"
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/moriyoshi/nyanjit"
	"github.com/moriyoshi/nyanjit/backend/abi"
	"github.com/moriyoshi/nyanjit/compile"
	"github.com/moriyoshi/nyanjit/ir"
	"github.com/moriyoshi/wao/objfile"
	"github.com/moriyoshi/wao/rt"
)

// Function indices are shared with the test through spike/guest/funcs.go.
const (
	fnAdd = iota
	fnSpin
	fnSpinNoPoll
	fnCallHost
	fnFib
	fnRecurNone
	fnRecurStackAddr
	fnTrapDeep
	fnHoldRegs
	fnHoldFloats
	fnCount
)

type gen struct {
	b   *nyanjit.Builder
	ctx nyanjit.Value
}

func newGen() *gen {
	b := nyanjit.NewBuilder()
	return &gen{b: b, ctx: b.ParamNative()}
}

func (g *gen) c(v uint64) nyanjit.Value { return g.b.ConstNative(uintptr(v)) }

func (g *gen) field(off uintptr) nyanjit.Value { return g.b.Add(g.ctx, g.c(uint64(off))) }

func (g *gen) exit(code uintptr, a0, a1, a2 nyanjit.Value) nyanjit.Value {
	return g.b.CallC(g.b.Load64(g.field(rt.OffExitFn)), g.ctx, g.c(uint64(code)), a0, a1, a2)
}

func (g *gen) callIndex(index uint64, args ...nyanjit.Value) nyanjit.Value {
	table := g.b.Load64(g.field(rt.OffFuncs))
	target := g.b.Load64(g.b.Add(table, g.c(index*8)))
	return g.b.CallC(target, append([]nyanjit.Value{g.ctx}, args...)...)
}

func (g *gen) trap(code uint64) {
	g.exit(rt.ExitTrap, g.c(code), g.c(0), g.c(0))
	g.b.Return(g.c(0))
}

func genAdd() *gen {
	g := newGen()
	a, b := g.b.ParamNative(), g.b.ParamNative()
	g.b.Return(g.b.Add(a, b))
	return g
}

func genSpin(poll bool) *gen {
	g := newGen()
	b := g.b
	n := b.ParamNative()
	acc, i := b.Var(g.c(7)), b.Var(n)
	loop, done, cont := b.NewLabel(), b.NewLabel(), b.NewLabel()
	var yield nyanjit.Label
	b.Bind(loop)
	b.Branch(b.IsZero(b.Get(i)), done)
	if poll {
		yield = b.NewLabel()
		guard := b.Load64(b.Add(b.Load64(g.field(rt.OffG)), g.c(rt.GStackGuardOffset)))
		b.Branch(b.Compare(guard, ir.BranchEqual, g.c(uint64(rt.StackPreempt))), yield)
	}
	b.Bind(cont)
	b.Set(acc, b.Add(b.Mul(b.Get(acc), g.c(31)), b.Get(i)))
	b.Set(i, b.Sub(b.Get(i), g.c(1)))
	b.Jump(loop)
	if poll {
		b.Bind(yield)
		g.exit(rt.ExitYield, g.c(0), g.c(0), g.c(0))
		b.Jump(cont)
	}
	b.Bind(done)
	b.Return(b.Get(acc))
	return g
}

func genCallHost() *gen {
	g := newGen()
	index, x := g.b.ParamNative(), g.b.ParamNative()
	r := g.exit(rt.ExitHost, index, x, g.c(0))
	g.b.Return(g.b.Add(r, g.c(1)))
	return g
}

func genFib() *gen {
	g := newGen()
	b := g.b
	n := b.ParamNative()
	base := b.NewLabel()
	b.Branch(b.Compare(n, ir.BranchBelow, g.c(2)), base)
	x := g.callIndex(fnFib, b.Sub(n, g.c(1)))
	y := g.callIndex(fnFib, b.Sub(n, g.c(2)))
	b.Return(b.Add(x, y))
	b.Bind(base)
	b.Return(n)
	return g
}

func genRecur(self uint64, check func(g *gen, overflow nyanjit.Label), after func(g *gen)) *gen {
	g := newGen()
	b := g.b
	n := b.ParamNative()
	base, overflow := b.NewLabel(), b.NewLabel()
	if check != nil {
		check(g, overflow)
	}
	b.Branch(b.IsZero(n), base)
	r := g.callIndex(self, b.Sub(n, g.c(1)))
	if after != nil {
		after(g)
	}
	b.Return(b.Add(r, g.c(1)))
	b.Bind(base)
	if after != nil {
		after(g)
	}
	b.Return(g.c(0))
	b.Bind(overflow)
	g.trap(1)
	return g
}

func checkStackAddr(g *gen, overflow nyanjit.Label) {
	b := g.b
	here := nyanjit.StackData[uint64](b).Addr()
	b.Branch(b.Compare(here, ir.BranchBelow, b.Load64(g.field(rt.OffStackLimit))), overflow)
}

func genTrapDeep() *gen {
	g := newGen()
	b := g.b
	n := b.ParamNative()
	boom := b.NewLabel()
	b.Branch(b.IsZero(n), boom)
	r := g.callIndex(fnTrapDeep, b.Sub(n, g.c(1)))
	b.Return(b.Add(r, g.c(1)))
	b.Bind(boom)
	g.trap(42)
	return g
}

// genHoldRegs keeps many values live across a host exit so they occupy the
// callee-saved registers the exit stub must restore.
func genHoldRegs() *gen {
	g := newGen()
	b := g.b
	x := b.ParamNative()
	vars := make([]nyanjit.Var, 12)
	for i := range vars {
		vars[i] = b.Var(b.Add(x, g.c(uint64(i+1)*0x101)))
	}
	r := g.exit(rt.ExitHost, g.c(0), x, g.c(0))
	sum := r
	for i := range vars {
		sum = b.Add(b.Mul(sum, g.c(3)), b.Get(vars[i]))
	}
	b.Return(sum)
	return g
}

func genHoldFloats() *gen {
	g := newGen()
	b := g.b
	x := b.ParamNative()
	vars := make([]nyanjit.Var, 12)
	f := b.FConvert(b.Float32(1.5), 64)
	for i := range vars {
		vars[i] = b.Var(b.FAdd(f, b.Float64(float64(i)*2)))
	}
	r := g.exit(rt.ExitHost, g.c(0), x, g.c(0))
	sum := b.Float64(0)
	for i := range vars {
		sum = b.FAdd(b.FMul(sum, b.Float64(2)), b.Get(vars[i]))
	}
	b.Return(b.Add(r, sum))
	return g
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: guestgen <output-dir>")
	}
	target, err := compile.NewTarget(compile.TargetSpec{Architecture: "arm64"})
	if err != nil {
		log.Fatal(err)
	}
	gens := [fnCount]struct {
		name string
		g    *gen
	}{
		fnAdd:            {"add", genAdd()},
		fnSpin:           {"spin", genSpin(true)},
		fnSpinNoPoll:     {"spinNoPoll", genSpin(false)},
		fnCallHost:       {"callHost", genCallHost()},
		fnFib:            {"fib", genFib()},
		fnRecurNone:      {"recurNone", genRecur(fnRecurNone, nil, nil)},
		fnRecurStackAddr: {"recurStackAddr", genRecur(fnRecurStackAddr, checkStackAddr, nil)},
		fnTrapDeep:       {"trapDeep", genTrapDeep()},
		fnHoldRegs:       {"holdRegs", genHoldRegs()},
		fnHoldFloats:     {"holdFloats", genHoldFloats()},
	}
	// adr x0, . ; ret ; then the offset of the read-only data.
	text := binary.LittleEndian.AppendUint32(nil, 0x10000000)
	text = binary.LittleEndian.AppendUint32(text, 0xd65f03c0)
	text = append(text, make([]byte, 8)...)
	rodata := binary.LittleEndian.AppendUint32(nil, fnCount)
	for _, f := range gens {
		program, err := f.g.b.Finish()
		if err != nil {
			log.Fatalf("%s: %v", f.name, err)
		}
		unit, err := compile.Lower(target, program, compile.Func{
			ABI: abi.C, Context: compile.ContextExternal,
			Stack: compile.StackPolicy{Practice: abi.StackPlatform, BytesAvailable: 4096},
		})
		if err != nil {
			log.Fatalf("%s: %v", f.name, err)
		}
		template, err := unit.Template()
		if err != nil {
			log.Fatalf("%s: %v", f.name, err)
		}
		if n := len(template.Relocations()); n != 0 {
			log.Fatalf("%s: %d relocations", f.name, n)
		}
		code, err := template.Bytes(nil)
		if err != nil {
			log.Fatalf("%s: %v", f.name, err)
		}
		text = append(text, make([]byte, -len(text)&15)...)
		rodata = binary.LittleEndian.AppendUint32(rodata, uint32(len(text)))
		text = append(text, code...)
		report := template.Report()
		fmt.Printf("%-16s %5d bytes  frame %4d  call-area %3d\n", f.name, len(code), report.StackBytes(), report.CallStackBytes())
	}
	text = append(text, make([]byte, -len(text)&15)...)
	binary.LittleEndian.PutUint64(text[8:], uint64(len(text)))
	text = append(text, rodata...)
	object := objfile.Object{Machine: elf.EM_AARCH64, Text: text, TextSymbol: "wao_spike_text"}
	path := filepath.Join(os.Args[1], "guest_linux_arm64.syso")
	if err := os.WriteFile(path, object.Bytes(), 0o644); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("wrote %s: %d bytes text, %d functions\n", path, len(text), fnCount)
}
