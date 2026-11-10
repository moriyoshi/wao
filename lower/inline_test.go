package lower

import (
	"bytes"
	"slices"
	"testing"

	"github.com/moriyoshi/wao/wasm"
)

// TestInline runs a loop that calls a leaf function with an early return, a
// branch to its function-level label and a local that must start at zero on
// every call, and checks that the call is inlined and gives the same results
// as the call, also when the caller is compiled from its own body after all.
func TestInline(t *testing.T) {
	// (func $f (param $a i32) (param $b i32) (result i32) (local $l i32)
	//   (if (i32.gt_s (local.get $a) (i32.const 100)) (then (return (i32.const 100))))
	//   (local.set $l (i32.add (local.get $l) (local.get $a)))
	//   (block (result i32)
	//     (i32.mul (local.get $l) (i32.const 2))
	//     (br_table 1 0 (i32.and (local.get $b) (i32.const 1))))
	//   (i32.add (local.get $b)))
	callee := []byte{1, 1, 0x7f,
		0x20, 0, 0x41, 0xe4, 0, 0x4a, 0x04, 0x40, 0x41, 0xe4, 0, 0x0f, 0x0b,
		0x20, 2, 0x20, 0, 0x6a, 0x21, 2,
		0x02, 0x7f, 0x20, 2, 0x41, 2, 0x6c, 0x20, 1, 0x41, 1, 0x71, 0x0e, 1, 1, 0, 0x0b,
		0x20, 1, 0x6a, 0x0b}
	// (func $run (param $n i32) (result i32) (local $i i32) (local $acc i32)
	//   (loop
	//     (local.set $acc (i32.add (local.get $acc) (call $f (i32.mul (local.get $i) (i32.const 13)) (local.get $i))))
	//     (br_if 0 (i32.lt_s (local.tee $i (i32.add (local.get $i) (i32.const 1))) (local.get $n))))
	//   (block $out (result i32)
	//     (block $a (block $b
	//       (br_table $b*1100 $a*948 $a (i32.and (local.get $acc) (i32.const 2047)))))
	//       (br $out (i32.add (local.get $acc) (i32.const 1))))
	//     (i32.add (local.get $acc) (i32.const 2))))
	// The br_table is big enough to be looked up in data, and it comes after
	// the copied callee's own br_table, so its position differs between the
	// inlined body and the original.
	run := []byte{1, 2, 0x7f,
		0x03, 0x40,
		0x20, 2, 0x20, 1, 0x41, 13, 0x6c, 0x20, 1, 0x10, 0, 0x6a, 0x21, 2,
		0x20, 1, 0x41, 1, 0x6a, 0x22, 1, 0x20, 0, 0x48, 0x0d, 0,
		0x0b,
		0x02, 0x7f, 0x02, 0x40, 0x02, 0x40, 0x20, 2, 0x41, 0xff, 0x0f, 0x71, 0x0e}
	run = append(run, uleb(2048)...)
	for i := range 2048 {
		run = append(run, byte(min(i/1100, 1)))
	}
	run = append(run, 1, 0x0b, 0x20, 2, 0x41, 1, 0x6a, 0x0c, 1, 0x0b, 0x20, 2, 0x41, 2, 0x6a, 0x0b, 0x0b)
	var code [][]byte
	for _, b := range [][]byte{callee, run} {
		code = append(code, append(uleb(uint64(len(b))), b...))
	}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, longSection(1, vector([][]byte{{0x60, 2, 0x7f, 0x7f, 1, 0x7f}, {0x60, 1, 0x7f, 1, 0x7f}}))...)
	module = append(module, longSection(3, vector([][]byte{{0}, {1}}))...)
	module = append(module, longSection(7, vector([][]byte{append([]byte{3}, "run\x00\x01"...)}))...)
	module = append(module, longSection(10, vector(code))...)
	m, err := wasm.Decode(module)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}

	inlined, from, err := inlineCalls(m)
	if err != nil {
		t.Fatal(err)
	}
	if from[0] != -1 || from[1] != 3 {
		t.Fatalf("inlined locals start at %v, want [-1 3]", from)
	}
	if err := inlined.Validate(); err != nil {
		t.Fatalf("inlined module: %v", err)
	}
	for _, x := range must(inlineDecode(inlined.Code[1].Body)) {
		if x.Op == wasm.OpCall {
			t.Fatal("the call is still there")
		}
	}

	want := func(n int32) uint64 {
		var acc int32
		for i := int32(0); ; {
			a, b := i*13, i
			r := int32(100)
			if a <= 100 {
				r = 2 * a
				if b&1 != 0 {
					r += b
				}
			}
			acc += r
			if i++; i >= n {
				if uint32(acc)&2047 < 1100 {
					return uint64(uint32(acc + 1))
				}
				return uint64(uint32(acc + 2))
			}
		}
	}
	for name, opt := range map[string]Options{"default": {}, "no inlining": {noInline: true}, "ssa": {ssaLocals: true}, "memory locals": {demote: 1},
		"reverted": {revertInlined: true}, "reverted, guarded": {revertInlined: true, guarded: true}} {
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
			for _, n := range []int32{1, 2, 9, 40} {
				got, err := in.Invoke("run", []uint64{uint64(n)})
				if err != nil || len(got) != 1 || got[0] != want(n) {
					t.Fatalf("run(%d) = %v, %v, want %d", n, got, err, want(n))
				}
			}
		})
	}
}

// TestInlineOutParam inlines a callee that returns a value through memory on
// both of its paths, and checks that the caller's load of it is forwarded
// from a local and still gives the same results; a callee with a path that
// does not store is copied without forwarding.
func TestInlineOutParam(t *testing.T) {
	// (func $get (param $p i32) (param $out i32) (result i32)
	//   (if (i32.lt_s (local.get $p) (i32.const 10))
	//     (then [store] (return (i32.const 1))))
	//   (i64.store (local.get $out) (i64.mul (i64.extend_i32_u (local.get $p)) (i64.const 3)))
	//   (i32.const 2))
	// where [store] is (i64.store (local.get $out) (i64.extend_i32_u (local.get $p))),
	// or nothing.
	get := func(store bool) []byte {
		b := []byte{0, 0x20, 0, 0x41, 10, 0x48, 0x04, 0x40}
		if store {
			b = append(b, 0x20, 1, 0x20, 0, 0xad, 0x37, 3, 0)
		}
		return append(b, 0x41, 1, 0x0f, 0x0b,
			0x20, 1, 0x20, 0, 0xad, 0x42, 3, 0x7e, 0x37, 3, 0,
			0x41, 2, 0x0b)
	}
	// (func $run (param $n i32) (result i64) (local $i i32) (local $acc i64) (local $sp i32)
	//   (local.set $sp (i32.const 64))
	//   (loop
	//     (drop (call $get (local.get $i) (i32.add (local.get $sp) (i32.const 8))))
	//     (local.set $acc (i64.add (local.get $acc) (i64.load offset=8 (local.get $sp))))
	//     (br_if 0 (i32.lt_s (local.tee $i (i32.add (local.get $i) (i32.const 1))) (local.get $n))))
	//   (local.get $acc))
	run := []byte{3, 1, 0x7f, 1, 0x7e, 1, 0x7f,
		0x41, 0xc0, 0, 0x21, 3,
		0x03, 0x40,
		0x20, 1, 0x20, 3, 0x41, 8, 0x6a, 0x10, 0, 0x1a,
		0x20, 2, 0x20, 3, 0x29, 3, 8, 0x7c, 0x21, 2,
		0x20, 1, 0x41, 1, 0x6a, 0x22, 1, 0x20, 0, 0x48, 0x0d, 0,
		0x0b,
		0x20, 2, 0x0b}
	want := func(n int) uint64 {
		var acc uint64
		for i := 0; i < max(n, 1); i++ {
			if i < 10 {
				acc += uint64(i)
			} else {
				acc += 3 * uint64(i)
			}
		}
		return acc
	}
	for _, store := range []bool{true, false} {
		var code [][]byte
		for _, b := range [][]byte{get(store), run} {
			code = append(code, append(uleb(uint64(len(b))), b...))
		}
		module := []byte("\x00asm\x01\x00\x00\x00")
		module = append(module, longSection(1, vector([][]byte{{0x60, 2, 0x7f, 0x7f, 1, 0x7f}, {0x60, 1, 0x7f, 1, 0x7e}}))...)
		module = append(module, longSection(3, vector([][]byte{{0}, {1}}))...)
		module = append(module, longSection(5, vector([][]byte{{0, 1}}))...)
		module = append(module, longSection(7, vector([][]byte{append([]byte{3}, "run\x00\x01"...)}))...)
		module = append(module, longSection(10, vector(code))...)
		m, err := wasm.Decode(module)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Validate(); err != nil {
			t.Fatal(err)
		}
		inlined, _, err := inlineCalls(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := inlined.Validate(); err != nil {
			t.Fatalf("inlined module: %v", err)
		}
		body := must(inlineDecode(inlined.Code[1].Body))
		forwarded := false
		for i, x := range body[:len(body)-1] {
			if x.Op == 0x29 && body[i+1].Op == wasm.OpDrop {
				forwarded = true
			}
		}
		if forwarded != store {
			t.Fatalf("callee stores on every path: %v; load forwarded: %v", store, forwarded)
		}
		if !store {
			// The caller reads memory the callee left alone on one path.
			continue
		}
		for name, opt := range map[string]Options{"default": {}, "memory locals": {demote: 1}} {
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
				for _, n := range []int{1, 2, 9, 40} {
					got, err := in.Invoke("run", []uint64{uint64(n)})
					if err != nil || len(got) != 1 || got[0] != want(n) {
						t.Fatalf("run(%d) = %v, %v, want %d", n, got, err, want(n))
					}
				}
			})
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestInlineCalling checks which callees that call are copied: one whose call
// sits under an if goes into any caller, and a larger one that always calls
// only into a small caller.
func TestInlineCalling(t *testing.T) {
	nops := func(n int) []byte { return bytes.Repeat([]byte{0x01}, n) }
	// $g: (i32.add (local.get 0) (i32.const 1))
	g := []byte{0, 0x20, 0, 0x41, 1, 0x6a, 0x0b}
	// $cond: (if (local.get 0) (then (local.set 0 (call $g (local.get 0))))) nop*70 (local.get 0)
	cond := append(append([]byte{0, 0x20, 0, 0x04, 0x40, 0x20, 0, 0x10, 0, 0x21, 0, 0x0b}, nops(70)...), 0x20, 0, 0x0b)
	// $always: (call $g (local.get 0)) nop*70
	always := append(append([]byte{0, 0x20, 0, 0x10, 0}, nops(70)...), 0x0b)
	// $small and $big: nop*k (loop (local.set 0 (call $always (call $cond (local.get 0))))
	//   (br_if 0 (i32.lt_s (local.get 0) (i32.const 100)))) (local.get 0)
	caller := func(k int) []byte {
		b := append([]byte{0}, nops(k)...)
		return append(b, 0x03, 0x40, 0x20, 0, 0x10, 1, 0x10, 2, 0x21, 0, 0x20, 0, 0x41, 0xe4, 0, 0x48, 0x0d, 0, 0x0b, 0x20, 0, 0x0b)
	}
	var code [][]byte
	for _, b := range [][]byte{g, cond, always, caller(0), caller(600)} {
		code = append(code, append(uleb(uint64(len(b))), b...))
	}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, longSection(1, vector([][]byte{{0x60, 1, 0x7f, 1, 0x7f}}))...)
	module = append(module, longSection(3, vector([][]byte{{0}, {0}, {0}, {0}, {0}}))...)
	module = append(module, longSection(10, vector(code))...)
	m, err := wasm.Decode(module)
	if err != nil {
		t.Fatal(err)
	}
	inlined, _, err := inlineCalls(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := inlined.Validate(); err != nil {
		t.Fatalf("inlined module: %v", err)
	}
	for def, want := range map[int][]uint32{3: {0, 0}, 4: {0, 2}} {
		var calls []uint32
		for _, x := range must(inlineDecode(inlined.Code[def].Body)) {
			if x.Op == wasm.OpCall {
				calls = append(calls, x.Index)
			}
		}
		if !slices.Equal(calls, want) {
			t.Errorf("function %d calls %v, want %v", def, calls, want)
		}
	}
}
