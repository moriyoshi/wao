package lower

import (
	"encoding/binary"
	"math"
	"runtime"
	"testing"
	"time"

	"github.com/moriyoshi/wao/wasm"
)

// loops is a module whose functions count their i32 argument down to zero
// and return the count, each looping through a different back edge: a, br_if;
// b, br; c, br_table.
func loops() []byte {
	count := []byte{0x20, 0x01, 0x41, 0x01, 0x6a, 0x21, 0x01} // acc += 1
	a := append([]byte{0x01, 0x01, 0x7f, 0x03, 0x40}, count...)
	a = append(a, 0x20, 0x00, 0x41, 0x01, 0x6b, 0x22, 0x00, 0x0d, 0x00, 0x0b, 0x20, 0x01, 0x0b)
	b := append([]byte{0x01, 0x01, 0x7f, 0x02, 0x40, 0x03, 0x40, 0x20, 0x00, 0x45, 0x0d, 0x01}, count...)
	b = append(b, 0x20, 0x00, 0x41, 0x01, 0x6b, 0x21, 0x00, 0x0c, 0x00, 0x0b, 0x0b, 0x20, 0x01, 0x0b)
	c := append([]byte{0x01, 0x01, 0x7f, 0x02, 0x40, 0x03, 0x40}, count...)
	c = append(c, 0x20, 0x00, 0x41, 0x01, 0x6b, 0x22, 0x00, 0x45, 0x0e, 0x01, 0x00, 0x01, 0x0b, 0x0b, 0x20, 0x01, 0x0b)
	code := []byte{3}
	for _, body := range [][]byte{a, b, c} {
		code = append(append(code, byte(len(body))), body...)
	}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, section(1, 1, 0x60, 1, 0x7f, 1, 0x7f)...)
	module = append(module, section(3, 3, 0, 0, 0)...)
	module = append(module, section(7, 3, 1, 'a', 0, 0, 1, 'b', 0, 1, 1, 'c', 0, 2)...)
	return append(module, section(10, code...)...)
}

// TestLoopsYield runs each loop shape for a while and collects garbage
// meanwhile: a loop that is never stopped holds every stop-the-world up.
func TestLoopsYield(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 2 {
		t.Skip("needs two Ps")
	}
	m, err := wasm.Decode(loops())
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
	for _, name := range []string{"a", "b", "c"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, "", Options{})
			in, err := w.store.Instantiate(image.Desc, mapCode(t, image.Text), w)
			if err != nil {
				t.Fatal(err)
			}
			const n = 1 << 30
			done := make(chan error, 1)
			var got []uint64
			go func() {
				var err error
				got, err = in.Invoke(name, []uint64{n})
				done <- err
			}()
			var worst time.Duration
			for running := true; running; {
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
					running = false
				default:
					start := time.Now()
					runtime.GC()
					worst = max(worst, time.Since(start))
					time.Sleep(time.Millisecond)
				}
			}
			if got[0] != n {
				t.Errorf("count = %d", got[0])
			}
			if in.Yields == 0 || worst > 250*time.Millisecond {
				t.Errorf("yields %d, worst GC %v", in.Yields, worst)
			}
			t.Logf("yields %d, worst GC %v", in.Yields, worst)
		})
	}
}

// TestRecursionYields runs a tree recursion whose cycle goes through an
// indirect call, g to h through the table and h back to g, and collects
// garbage meanwhile. Where guest code polls, only h, which the table holds
// and the host can call, does.
func TestRecursionYields(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 2 {
		t.Skip("needs two Ps")
	}
	// (func $g (param i32) (result i32)
	//   (if (i32.lt_s (local.get 0) (i32.const 2)) (then (return (i32.const 1))))
	//   (i32.add (call_indirect (i32.sub (local.get 0) (i32.const 1)) (i32.const 0))
	//            (call_indirect (i32.sub (local.get 0) (i32.const 2)) (i32.const 0))))
	// (func $h (param i32) (result i32) (call $g (local.get 0)))
	g := []byte{0, 0x20, 0, 0x41, 2, 0x48, 0x04, 0x40, 0x41, 1, 0x0f, 0x0b,
		0x20, 0, 0x41, 1, 0x6b, 0x41, 0, 0x11, 0, 0,
		0x20, 0, 0x41, 2, 0x6b, 0x41, 0, 0x11, 0, 0, 0x6a, 0x0b}
	h := []byte{0, 0x20, 0, 0x10, 0, 0x0b}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, section(1, 1, 0x60, 1, 0x7f, 1, 0x7f)...)
	module = append(module, section(3, 2, 0, 0)...)
	module = append(module, section(4, 1, 0x70, 0, 1)...)
	module = append(module, section(7, 1, 1, 'h', 0, 1)...)
	module = append(module, section(9, 1, 0, 0x41, 0, 0x0b, 1, 1)...)
	code := []byte{2, byte(len(g))}
	code = append(append(append(code, g...), byte(len(h))), h...)
	module = append(module, section(10, code...)...)
	m, err := wasm.Decode(module)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	c := &compiler{m: m}
	if err := c.findRecursion(); err != nil {
		t.Fatal(err)
	}
	if c.recursive[0] || !c.recursive[1] {
		t.Fatalf("recursive = %v, want only h", c.recursive)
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
	const n = 36
	done := make(chan error, 1)
	var got []uint64
	go func() {
		var err error
		got, err = in.Invoke("h", []uint64{n})
		done <- err
	}()
	var worst time.Duration
	for running := true; running; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			running = false
		default:
			start := time.Now()
			runtime.GC()
			worst = max(worst, time.Since(start))
			time.Sleep(time.Millisecond)
		}
	}
	fib := []uint64{1, 1}
	for len(fib) <= n {
		fib = append(fib, fib[len(fib)-1]+fib[len(fib)-2])
	}
	if got[0] != fib[n] {
		t.Errorf("h(%d) = %d, want %d", n, got[0], fib[n])
	}
	if in.Yields == 0 || worst > 250*time.Millisecond {
		t.Errorf("yields %d, worst GC %v", in.Yields, worst)
	}
	t.Logf("yields %d, worst GC %v", in.Yields, worst)
}

// TestPreemptionKeepsState runs a loop that keeps integer, float and vector
// values and a compare result live everywhere in it, and collects garbage
// meanwhile, so the guest is stopped and resumed at many points of the loop.
func TestPreemptionKeepsState(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 2 {
		t.Skip("needs two Ps")
	}
	const ints, floats = 10, 8
	// Local 0 counts down; then ints i64s, floats f64s and one v128.
	vec := byte(1 + ints + floats)
	var body []byte
	for k := range ints {
		// a_k = a_k * (2k+3) + i + k
		body = append(body, 0x20, byte(1+k), 0x42)
		body = append(body, sleb(int64(2*k+3))...)
		body = append(body, 0x7e, 0x20, 0, 0xad, 0x7c, 0x42)
		body = append(body, sleb(int64(k))...)
		body = append(body, 0x7c, 0x21, byte(1+k))
	}
	for k := range floats {
		// f_k = f_k + i + k
		body = append(body, 0x20, byte(1+ints+k), 0x20, 0, 0xb8, 0xa0, 0x44)
		body = binary.LittleEndian.AppendUint64(body, math.Float64bits(float64(k)))
		body = append(body, 0xa0, 0x21, byte(1+ints+k))
	}
	// v = v + splat(i)
	body = append(body, 0x20, vec, 0x20, 0, 0xfd, 0x11, 0xfd, 0xae, 0x01, 0x21, vec)
	// i -= 1; br_if i != 0
	body = append(body, 0x20, 0, 0x41, 1, 0x6b, 0x22, 0, 0x0d, 0)
	f := []byte{3, ints, 0x7e, floats, 0x7c, 1, 0x7b, 0x03, 0x40}
	f = append(append(f, body...), 0x0b)
	f = append(f, 0x42, 0)
	for k := range ints {
		f = append(f, 0x20, byte(1+k), 0x85)
	}
	for k := range floats {
		f = append(f, 0x20, byte(1+ints+k), 0xbd, 0x85)
	}
	f = append(f, 0x20, vec, 0xfd, 0x1d, 0, 0x85, 0x20, vec, 0xfd, 0x1d, 1, 0x85, 0x0b)
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, longSection(1, vector([][]byte{{0x60, 1, 0x7f, 1, 0x7e}}))...)
	module = append(module, longSection(3, vector([][]byte{{0}}))...)
	module = append(module, longSection(7, vector([][]byte{{1, 'f', 0, 0}}))...)
	module = append(module, longSection(10, vector([][]byte{append(uleb(uint64(len(f))), f...)}))...)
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
	const n = 1 << 24
	var a [ints]uint64
	var fl [floats]float64
	var v [4]uint32
	for i := uint32(n); i != 0; i-- {
		for k := range a {
			a[k] = a[k]*uint64(2*k+3) + uint64(i) + uint64(k)
		}
		for k := range fl {
			fl[k] = fl[k] + float64(i) + float64(k)
		}
		for l := range v {
			v[l] += i
		}
	}
	var want uint64
	for _, x := range a {
		want ^= x
	}
	for _, x := range fl {
		want ^= math.Float64bits(x)
	}
	want ^= uint64(v[0]) | uint64(v[1])<<32
	want ^= uint64(v[2]) | uint64(v[3])<<32

	done := make(chan error, 1)
	var got []uint64
	go func() {
		var err error
		got, err = in.Invoke("f", []uint64{n})
		done <- err
	}()
	for running := true; running; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			running = false
		default:
			runtime.GC()
			time.Sleep(100 * time.Microsecond)
		}
	}
	if got[0] != want {
		t.Errorf("f = %#x, want %#x", got[0], want)
	}
	if in.Yields < 100 {
		t.Errorf("yields %d", in.Yields)
	}
	t.Logf("yields %d", in.Yields)
}
