package guest

import (
	"bytes"
	"errors"
	"fmt"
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

const (
	hostDouble = iota
	hostNested
	hostGrow
	hostPanic
	hostFail
)

var (
	funcs     = Funcs()
	errFailed = errors.New("host failed")
	sink      atomic.Pointer[[]byte]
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

func host(in *rt.Instance, index, a0, _ uintptr) (uintptr, error) {
	switch index {
	case hostDouble:
		return a0 * 2, nil
	case hostNested:
		if a0 == 0 {
			return 0, nil
		}
		return in.Call(funcs[FnCallHost], hostNested, a0-1)
	case hostGrow:
		garbage := make([]byte, 4096)
		sink.Store(&garbage)
		growStack(300)
		return a0 * 2, nil
	case hostPanic:
		panic("host panic")
	case hostFail:
		return 0, errFailed
	}
	return 0, fmt.Errorf("bad host index %d", index)
}

func newInstance(t testing.TB, stack int) *rt.Instance {
	store, err := rt.NewStore(stack)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store.NewInstance(funcs, host)
}

func spinSum(n uintptr) uintptr {
	acc := uintptr(7)
	for ; n != 0; n-- {
		acc = acc*31 + n
	}
	return acc
}

func fib(n uintptr) uintptr {
	if n < 2 {
		return n
	}
	return fib(n-1) + fib(n-2)
}

func holdRegs(x, r uintptr) uintptr {
	sum := r
	for i := uintptr(0); i < 12; i++ {
		sum = sum*3 + x + (i+1)*0x101
	}
	return sum
}

func holdFloats(r uintptr) uintptr {
	sum := 0.0
	for i := 0; i < 12; i++ {
		sum = sum*2 + 1.5 + float64(i)*2
	}
	return r + uintptr(math.Float64bits(sum))
}

func must(t testing.TB, in *rt.Instance, want uintptr, fn int, args ...uintptr) {
	t.Helper()
	got, err := in.Call(funcs[fn], args...)
	if err != nil || got != want {
		t.Fatalf("fn %d(%v) = %#x, %v; want %#x", fn, args, got, err, want)
	}
}

func TestBasics(t *testing.T) {
	in := newInstance(t, 1<<20)
	must(t, in, 42, FnAdd, 20, 22)
	must(t, in, spinSum(100000), FnSpin, 100000)
	must(t, in, spinSum(100000), FnSpinNoPoll, 100000)
	must(t, in, 11, FnCallHost, hostDouble, 5)
	must(t, in, fib(20), FnFib, 20)
	must(t, in, 1000, FnRecurNone, 1000)
	must(t, in, 1000, FnRecurStackAddr, 1000)
	must(t, in, 41, FnCallHost, hostNested, 40)
	must(t, in, holdRegs(9, 18), FnHoldRegs, 9)
	must(t, in, holdFloats(18), FnHoldFloats, 9)
}

func wantTrap(t testing.TB, err error, code uintptr) {
	t.Helper()
	var trap *rt.TrapError
	if !errors.As(err, &trap) || trap.Code != code {
		t.Fatalf("err = %v, want trap %d", err, code)
	}
}

func TestTrapUnwinds(t *testing.T) {
	in := newInstance(t, 1<<20)
	for i := 0; i < 1000; i++ {
		_, err := in.Call(funcs[FnTrapDeep], 200)
		wantTrap(t, err, 42)
	}
	must(t, in, 42, FnAdd, 20, 22)
}

func TestStackExhaustionTraps(t *testing.T) {
	in := newInstance(t, 1<<20)
	for i := 0; i < 50; i++ {
		_, err := in.Call(funcs[FnRecurStackAddr], 1<<40)
		wantTrap(t, err, 1)
	}
	must(t, in, 1000, FnRecurStackAddr, 1000)
}

func TestHostErrorAndPanicUnwind(t *testing.T) {
	in := newInstance(t, 1<<20)
	if _, err := in.Call(funcs[FnCallHost], hostFail, 0); !errors.Is(err, errFailed) {
		t.Fatalf("err = %v", err)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("no panic")
			}
		}()
		in.Call(funcs[FnCallHost], hostPanic, 0)
	}()
	must(t, in, 42, FnAdd, 20, 22)
	must(t, in, 41, FnCallHost, hostNested, 40)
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
	var calls, migrations, failures atomic.Int64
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
			check := func(want uintptr, fn int, args ...uintptr) {
				if got, err := in.Call(funcs[fn], args...); err != nil || got != want {
					fail("fn %d(%v) = %#x, %v; want %#x", fn, args, got, err, want)
				}
			}
			for time.Now().Before(deadline) && failures.Load() == 0 {
				tid := syscall.Gettid()
				x := uintptr(r.Intn(1000))
				switch r.Intn(9) {
				case 0:
					check(x+1, FnAdd, x, 1)
				case 1:
					check(spinSum(200000+x), FnSpin, 200000+x)
				case 2:
					check(2*x+1, FnCallHost, hostGrow, x)
				case 3:
					check(x%50+1, FnCallHost, hostNested, x%50)
				case 4:
					check(fib(x%18), FnFib, x%18)
				case 5:
					_, err := in.Call(funcs[FnTrapDeep], x)
					var trap *rt.TrapError
					if !errors.As(err, &trap) || trap.Code != 42 {
						fail("trap: %v", err)
					}
				case 6:
					check(holdRegs(x, x*2), FnHoldRegs, x)
				case 7:
					check(holdFloats(x*2), FnHoldFloats, x)
				case 8:
					_, err := in.Call(funcs[FnRecurStackAddr], 1<<40)
					var trap *rt.TrapError
					if !errors.As(err, &trap) || trap.Code != 1 {
						fail("exhaust: %v", err)
					}
				}
				calls.Add(1)
				if syscall.Gettid() != tid {
					migrations.Add(1)
				}
			}
		}(int64(w) + 1)
	}
	wg.Wait()
	close(stop)
	background.Wait()
	trace.Stop()
	pprof.StopCPUProfile()
	t.Logf("calls=%d migrations=%d gcs=%d sigurg=%d profile=%d bytes workers=%d GOMAXPROCS=%d",
		calls.Load(), migrations.Load(), gcs.Load(), signals.Load(), profile.Len(), workers, runtime.GOMAXPROCS(0))
	if migrations.Load() == 0 {
		t.Error("no goroutine migrated, so migration was not exercised")
	}
	if profile.Len() == 0 {
		t.Error("empty CPU profile")
	}
}

// gcLatencyDuring reports the slowest runtime.GC while the guest function runs.
func gcLatencyDuring(t *testing.T, fn int, n uintptr) (run, worst time.Duration, yields int) {
	in := newInstance(t, 1<<20)
	done := make(chan time.Duration, 1)
	start := make(chan struct{})
	go func() {
		close(start)
		begin := time.Now()
		if got, err := in.Call(funcs[fn], n); err != nil || got != spinSum(n) {
			t.Errorf("spin = %#x, %v", got, err)
		}
		done <- time.Since(begin)
	}()
	<-start
	time.Sleep(20 * time.Millisecond)
	for {
		select {
		case run = <-done:
			return run, worst, in.Yields
		default:
		}
		begin := time.Now()
		runtime.GC()
		if d := time.Since(begin); d > worst {
			worst = d
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestYieldKeepsGCResponsive(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(2))
	const n = 1 << 30
	run, polled, yields := gcLatencyDuring(t, FnSpin, n)
	t.Logf("polling:    guest ran %v, worst GC %v, yields %d", run, polled, yields)
	run, unpolled, _ := gcLatencyDuring(t, FnSpinNoPoll, n)
	t.Logf("no polling: guest ran %v, worst GC %v", run, unpolled)
	if yields == 0 {
		t.Error("guest never yielded")
	}
	if polled > 50*time.Millisecond {
		t.Errorf("worst GC with polling = %v", polled)
	}
}

func benchmarkRecursion(b *testing.B, fn int) {
	in := newInstance(b, 1<<24)
	const depth = 1000
	b.ResetTimer()
	for i := 0; i < b.N; i += depth {
		if got, err := in.Call(funcs[fn], depth); err != nil || got != depth {
			b.Fatal(got, err)
		}
	}
}

func BenchmarkCallNoCheck(b *testing.B)   { benchmarkRecursion(b, FnRecurNone) }
func BenchmarkCallStackAddr(b *testing.B) { benchmarkRecursion(b, FnRecurStackAddr) }

func BenchmarkEnterExit(b *testing.B) {
	in := newInstance(b, 1<<20)
	for i := 0; i < b.N; i++ {
		in.Call(funcs[FnAdd], 1, 2)
	}
}

func BenchmarkHostCall(b *testing.B) {
	in := newInstance(b, 1<<20)
	for i := 0; i < b.N; i++ {
		in.Call(funcs[FnCallHost], hostDouble, 1)
	}
}
