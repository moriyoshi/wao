package lower

import (
	"github.com/moriyoshi/nyanjit/ir"
	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/wasm"
)

// thunk builds the guest-callable stub for import i. It moves the arguments
// into the host slots, exits to Go, and returns the results.
func (c *compiler) thunk(i int) (*ir.SealedProgram, error) {
	sig := &c.types[c.funcSig[i]]
	pb := ir.NewProgramBuilder()
	f := &function{c: c, pb: pb, cur: pb.Entry(), open: true, sig: sig, traps: map[uintptr]ir.Block{}, zero: map[uint8]int{}}
	entry := pb.Entry()
	f.ctx = pb.Param(entry, ir.Scalar(64))
	regs := min(len(sig.Params), c.regArgs)
	args := make([]int, len(sig.Params))
	for j := 0; j < regs; j++ {
		args[j] = pb.Param(entry, scalar(sig.Params[j]))
	}
	host := f.ctxField(rt.OffHostSlots)
	if len(sig.Params) > regs || len(sig.Results) > 1 {
		slots := f.ctxField(rt.OffSlots)
		for j := regs; j < len(sig.Params); j++ {
			args[j] = f.loadValue(f.add64(slots, uint64(j-regs)*8), sig.Params[j])
		}
		f.thunkBody(host, slots, args, i)
	} else {
		f.thunkBody(host, 0, args, i)
	}
	return pb.Seal()
}

func (f *function) thunkBody(host, slots int, args []int, i int) {
	sig := f.sig
	for j, v := range args {
		if width(sig.Params[j]) == 32 {
			v = f.castU(v, 64)
		}
		f.storeValue(f.add64(host, uint64(j)*8), v, wasm.I64)
	}
	f.exitCall(f.cur, rt.ExitHost, f.constant(64, uint64(i)))
	var first int
	for j, t := range sig.Results {
		v := f.loadValue(f.add64(host, uint64(j)*8), t)
		if j == 0 {
			first = v
			continue
		}
		f.storeValue(f.add64(slots, uint64(j-1)*8), v, t)
	}
	if len(sig.Results) == 0 {
		first = f.constant(64, 0)
	}
	f.pb.Return(f.cur, first)
}
