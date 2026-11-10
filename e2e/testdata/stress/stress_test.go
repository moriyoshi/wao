package stress

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/rand"
	"os"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wao/rt"
)

var (
	errFailed = errors.New("host failed")
	sink      atomic.Pointer[[]byte]
	i64Sig    = rt.Sig{Params: []byte{rt.I64}, Results: []byte{rt.I64}}
)

//go:noinline
func growStack(depth int) int {
	var frame [2048]byte
	frame[depth%len(frame)] = byte(depth)
	if depth == 0 {
		return int(frame[0])
	}
	return growStack(depth-1) + int(frame[depth%len(frame)])
}

type host struct{ in *rt.Instance }

func (h *host) Func(module, name string) (rt.FuncImport, bool) {
	if module != "env" {
		return rt.FuncImport{}, false
	}
	switch name {
	case "double":
		return rt.FuncImport{Sig: i64Sig, Func: func(a, r []uint64) error { r[0] = a[0] * 2; return nil }}, true
	case "nested":
		return rt.FuncImport{Sig: i64Sig, Func: func(a, r []uint64) error {
			if a[0] == 0 {
				r[0] = 0
				return nil
			}
			out, err := h.in.Invoke("nested_w", []uint64{a[0] - 1})
			if err != nil {
				return err
			}
			r[0] = out[0]
			return nil
		}}, true
	case "grow":
		return rt.FuncImport{Sig: i64Sig, Func: func(a, r []uint64) error {
			garbage := make([]byte, 4096)
			sink.Store(&garbage)
			growStack(300)
			r[0] = a[0] * 2
			return nil
		}}, true
	case "fail":
		return rt.FuncImport{Sig: i64Sig, Func: func(_, _ []uint64) error { return errFailed }}, true
	case "boom":
		return rt.FuncImport{Func: func(_, _ []uint64) error { panic("host panic") }}, true
	case "doublef":
		return rt.FuncImport{Sig: rt.Sig{Params: []byte{rt.F64}, Results: []byte{rt.F64}}, Func: func(a, r []uint64) error {
			r[0] = math.Float64bits(math.Float64frombits(a[0]) * 2)
			return nil
		}}, true
	}
	return rt.FuncImport{}, false
}

func (*host) Memory(_, _ string) (*rt.Memory, bool) { return nil, false }
func (*host) Table(_, _ string) (*rt.Table, bool)   { return nil, false }
func (*host) Global(_, _ string) (*rt.Global, bool) { return nil, false }

func newInstance(t testing.TB, stack int) *rt.Instance {
	store, err := rt.NewStore(stack)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	h := &host{}
	in, err := instantiateGuest(store, h)
	if err != nil {
		t.Fatal(err)
	}
	h.in = in
	return in
}

func spinSum(n uint64) uint64 {
	acc := uint64(7)
	for ; n != 0; n-- {
		acc = acc*31 + n
	}
	return acc
}

func fib(n uint64) uint64 {
	if n < 2 {
		return n
	}
	return fib(n-1) + fib(n-2)
}

func memsum(n uint64) uint64 {
	acc := uint64(0)
	for ; n != 0; n-- {
		acc += acc + n
	}
	return acc
}

func hold(x uint64) uint64 {
	sum := x * 2
	for i := uint64(0); i < 12; i++ {
		sum = sum*3 + x + (i+1)*0x101
	}
	return sum
}

func holdf(x float64) float64 {
	sum := x * 2
	for i := 0; i < 12; i++ {
		sum = sum*2 + x + 1.5 + float64(i)*2
	}
	return sum
}

func manyArgs() ([]uint64, uint64) {
	args := make([]uint64, 10)
	var want uint64
	for i := range args {
		args[i] = uint64(i)*7 + 3
		want += args[i] * uint64(i+1)
	}
	return args, want
}

func must(t testing.TB, in *rt.Instance, want uint64, name string, args ...uint64) {
	t.Helper()
	got, err := in.Invoke(name, args)
	if err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("%s(%v) = %v, %v; want %#x", name, args, got, err, want)
	}
}

func wantTrap(t testing.TB, err error, code uintptr) {
	t.Helper()
	var trap *rt.TrapError
	if !errors.As(err, &trap) || trap.Code != code {
		t.Fatalf("err = %v, want trap %d", err, code)
	}
}

func TestBasics(t *testing.T) {
	in := newInstance(t, 1<<20)
	// memsum below overwrites this segment.
	must(t, in, binary.LittleEndian.Uint64([]byte("wao!wao!")), "dataload", 0)
	must(t, in, 42, "add", 20, 22)
	must(t, in, spinSum(100000), "spin", 100000)
	must(t, in, fib(20), "fib", 20)
	must(t, in, fib(20), "fibi", 20)
	must(t, in, 1000, "recur", 1000)
	must(t, in, memsum(5000), "memsum", 5000)
	must(t, in, 11, "double_w", 5)
	must(t, in, 41, "nested_w", 40)
	must(t, in, hold(9), "hold", 9)
	must(t, in, math.Float64bits(holdf(2.5)), "holdf", math.Float64bits(2.5))
	args, want := manyArgs()
	must(t, in, want, "many", args...)
	must(t, in, 7*8, "multi_w", 6)
	must(t, in, 5, "bump", 5)
	must(t, in, 12, "bump", 7)
	if v, ok := in.GlobalBits("counter"); !ok || v != 12 {
		t.Fatalf("counter = %d, %v", v, ok)
	}
	got, err := in.Invoke("multi", []uint64{4})
	if err != nil || len(got) != 2 || got[0] != 5 || got[1] != 6 {
		t.Fatalf("multi = %v, %v", got, err)
	}
	must(t, in, 1, "grow_memory", 3)
	if pages := in.Memory.Pages; pages != 4 {
		t.Fatalf("pages = %d", pages)
	}
	must(t, in, 0xffffffff, "grow_memory", 1000)
}

func TestTrapsUnwind(t *testing.T) {
	in := newInstance(t, 1<<20)
	for i := 0; i < 1000; i++ {
		_, err := in.Invoke("trapdeep", []uint64{200})
		wantTrap(t, err, rt.TrapUnreachable)
	}
	_, err := in.Invoke("oob", []uint64{0})
	wantTrap(t, err, rt.TrapMemoryOutOfBounds)
	must(t, in, 42, "add", 20, 22)
}

func TestStackExhaustionTraps(t *testing.T) {
	in := newInstance(t, 1<<20)
	for i := 0; i < 50; i++ {
		_, err := in.Invoke("recur", []uint64{1 << 40})
		wantTrap(t, err, rt.TrapStackExhausted)
	}
	must(t, in, 1000, "recur", 1000)
}

func TestHostErrorAndPanicUnwind(t *testing.T) {
	in := newInstance(t, 1<<20)
	if _, err := in.Invoke("fail_w", []uint64{1}); !errors.Is(err, errFailed) {
		t.Fatalf("err = %v", err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("no panic")
			}
		}()
		in.Invoke("boom_w", nil)
	}()
	must(t, in, 42, "add", 20, 22)
	must(t, in, 41, "nested_w", 40)
}

func stressDuration() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("WAO_STRESS")); err == nil {
		return d
	}
	return 5 * time.Second
}

func TestStress(t *testing.T) {
	duration := stressDuration()
	stop := make(chan struct{})
	var background sync.WaitGroup
	loop := func(f func()) {
		background.Add(1)
		go func() {
			defer background.Done()
			for {
				select {
				case <-stop:
					return
				default:
					f()
				}
			}
		}()
	}
	var gcs, signals atomic.Int64
	loop(func() { runtime.GC(); gcs.Add(1) })
	loop(func() {
		tasks, _ := os.ReadDir("/proc/self/task")
		for _, task := range tasks {
			tid, _ := strconv.Atoi(task.Name())
			if syscall.Tgkill(os.Getpid(), tid, syscall.SIGURG) == nil {
				signals.Add(1)
			}
		}
		time.Sleep(200 * time.Microsecond)
	})

	runtime.SetCPUProfileRate(2000)
	var profile bytes.Buffer
	pprof.StartCPUProfile(&profile)
	if err := trace.Start(io.Discard); err != nil {
		t.Fatal(err)
	}

	workers := 4 * runtime.GOMAXPROCS(0)
	var wg sync.WaitGroup
	var calls, migrations, failures, yields atomic.Int64
	deadline := time.Now().Add(duration)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			in := newInstance(t, 1<<20)
			r := rand.New(rand.NewSource(seed))
			fail := func(format string, args ...any) {
				failures.Add(1)
				t.Errorf(format, args...)
			}
			check := func(want uint64, name string, args ...uint64) {
				got, err := in.Invoke(name, args)
				if err != nil || len(got) != 1 || got[0] != want {
					fail("%s(%v) = %v, %v; want %#x", name, args, got, err, want)
				}
			}
			expectTrap := func(code uintptr, name string, args ...uint64) {
				_, err := in.Invoke(name, args)
				var trap *rt.TrapError
				if !errors.As(err, &trap) || trap.Code != code {
					fail("%s: %v, want trap %d", name, err, code)
				}
			}
			for time.Now().Before(deadline) && failures.Load() == 0 {
				tid := syscall.Gettid()
				x := uint64(r.Intn(1000))
				switch r.Intn(13) {
				case 0:
					check(x+1, "add", x, 1)
				case 1:
					check(spinSum(200000+x), "spin", 200000+x)
				case 2:
					check(2*x+1, "grow_w", x)
				case 3:
					check(x%50+1, "nested_w", x%50)
				case 4:
					check(fib(x%18), "fib", x%18)
				case 5:
					check(fib(x%16), "fibi", x%16)
				case 6:
					expectTrap(rt.TrapUnreachable, "trapdeep", x)
				case 7:
					check(hold(x), "hold", x)
				case 8:
					f := float64(x) + 0.25
					check(math.Float64bits(holdf(f)), "holdf", math.Float64bits(f))
				case 9:
					expectTrap(rt.TrapStackExhausted, "recur", 1<<40)
				case 10:
					check(memsum(x), "memsum", x)
				case 11:
					expectTrap(rt.TrapMemoryOutOfBounds, "oob", x)
				case 12:
					args, want := manyArgs()
					check(want, "many", args...)
					check((x+1)*(x+2), "multi_w", x)
				}
				calls.Add(1)
				if syscall.Gettid() != tid {
					migrations.Add(1)
				}
			}
			yields.Add(int64(in.Yields))
		}(int64(w) + 1)
	}
	wg.Wait()
	close(stop)
	background.Wait()
	trace.Stop()
	pprof.StopCPUProfile()
	t.Logf("calls=%d migrations=%d yields=%d gcs=%d sigurg=%d profile=%d bytes workers=%d GOMAXPROCS=%d",
		calls.Load(), migrations.Load(), yields.Load(), gcs.Load(), signals.Load(), profile.Len(), workers, runtime.GOMAXPROCS(0))
	if migrations.Load() == 0 {
		t.Error("no goroutine migrated, so migration was not exercised")
	}
	if profile.Len() == 0 {
		t.Error("empty CPU profile")
	}
}

func TestPollingKeepsGCResponsive(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(2))
	in := newInstance(t, 1<<20)
	const n = 1 << 30
	done := make(chan time.Duration, 1)
	go func() {
		begin := time.Now()
		got, err := in.Invoke("spin", []uint64{n})
		if err != nil || got[0] != spinSum(n) {
			t.Errorf("spin = %v, %v", got, err)
		}
		done <- time.Since(begin)
	}()
	time.Sleep(20 * time.Millisecond)
	var run, worst time.Duration
	for run == 0 {
		select {
		case run = <-done:
			continue
		default:
		}
		begin := time.Now()
		runtime.GC()
		if d := time.Since(begin); d > worst {
			worst = d
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Logf("guest ran %v, worst GC %v, yields %d", run, worst, in.Yields)
	if worst > 50*time.Millisecond || in.Yields == 0 {
		t.Errorf("worst GC %v with %d yields", worst, in.Yields)
	}
}

func BenchmarkCall(b *testing.B) {
	in := newInstance(b, 1<<24)
	const depth = 1000
	b.ResetTimer()
	for i := 0; i < b.N; i += depth {
		if _, err := in.Invoke("recur", []uint64{depth}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkInvoke(b *testing.B) {
	in := newInstance(b, 1<<20)
	args := []uint64{1, 2}
	for i := 0; i < b.N; i++ {
		in.Invoke("add", args)
	}
}

func BenchmarkHostCall(b *testing.B) {
	in := newInstance(b, 1<<20)
	args := []uint64{1}
	for i := 0; i < b.N; i++ {
		in.Invoke("double_w", args)
	}
}
