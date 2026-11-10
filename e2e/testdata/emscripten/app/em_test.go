package emtest

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/rt/emscripten"
)

type result struct {
	stdout, stderr string
	code           int32
	err            error
	module         *emscripten.Module
}

type instantiate func(*rt.Store, *emscripten.Config) (*emscripten.Module, error)

func run(t *testing.T, fn instantiate, config emscripten.Config) result {
	t.Helper()
	store, err := rt.NewStore(8 << 20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	var stdout, stderr bytes.Buffer
	config.Stdout, config.Stderr = &stdout, &stderr
	m, err := fn(store, &config)
	if err != nil {
		t.Fatal(err)
	}
	code, err := m.Run()
	return result{stdout.String(), stderr.String(), code, err, m}
}

func expected(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("expected/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func helloConfig() emscripten.Config {
	return emscripten.Config{Program: "/tmp/g/hello.js", Args: []string{"Hello", "7"}, Stdin: strings.NewReader("a line\n")}
}

func TestHello(t *testing.T) {
	r := run(t, instantiateHello, helloConfig())
	if r.err != nil {
		t.Fatal(r.err)
	}
	if want := expected(t, "hello.txt"); r.stdout != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", r.stdout, want)
	}
	if want := expected(t, "hello.err"); r.stderr != want {
		t.Errorf("stderr = %q, want %q", r.stderr, want)
	}
	if r.code != 7 {
		t.Errorf("exit status %d, want 7", r.code)
	}
}

func TestExitAndEnvironment(t *testing.T) {
	config := helloConfig()
	config.Args = []string{"x", "1", "9"}
	config.Env = []string{"A=1", "WAO_TEST=from go"}
	r := run(t, instantiateHello, config)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.code != 9 {
		t.Errorf("exit status %d, want 9", r.code)
	}
	if !strings.Contains(r.stdout, "WAO_TEST=from go\n") {
		t.Errorf("stdout:\n%s", r.stdout)
	}
}

func compare(t *testing.T, fn instantiate, name string) result {
	t.Helper()
	r := run(t, fn, emscripten.Config{Stdin: strings.NewReader("a line\n")})
	if r.err != nil {
		t.Fatal(r.err)
	}
	if want := expected(t, name+".txt"); r.stdout != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", r.stdout, want)
	}
	if r.code != 0 {
		t.Errorf("exit status %d", r.code)
	}
	return r
}

func TestFiles(t *testing.T)  { compare(t, instantiateFiles, "files") }
func TestCxx(t *testing.T)    { compare(t, instantiateCxx, "cxx") }
func TestSQLite(t *testing.T) { compare(t, instantiateSql, "sql") }

func TestMemoryGrowth(t *testing.T) {
	r := compare(t, instantiateMemtime, "memtime")
	if n := len(r.module.Memory()); n < 64<<20 {
		t.Errorf("memory is %d bytes after allocating 64MiB", n)
	}
}

func TestTimeZones(t *testing.T) {
	for zone, name := range map[string]string{"America/New_York": "New_York", "Asia/Tokyo": "Tokyo", "Australia/Sydney": "Sydney"} {
		t.Run(name, func(t *testing.T) {
			location, err := time.LoadLocation(zone)
			if err != nil {
				t.Fatal(err)
			}
			r := run(t, instantiateTz, emscripten.Config{Location: location})
			if r.err != nil {
				t.Fatal(r.err)
			}
			if want := expected(t, "tz_"+name+".txt"); r.stdout != want {
				t.Errorf("stdout:\n%s\nwant:\n%s", r.stdout, want)
			}
		})
	}
}

func TestBadPointer(t *testing.T) {
	r := run(t, instantiateFaults, emscripten.Config{Args: []string{"efault"}})
	if r.err != nil {
		t.Fatal(r.err)
	}
	if want := "started\nwrite=-1 errno=Bad address\n"; r.stdout != want {
		t.Errorf("stdout = %q, want %q", r.stdout, want)
	}
}

func TestSharedFilesystem(t *testing.T) {
	fs := emscripten.NewMemFS()
	r := run(t, instantiateSql, emscripten.Config{FS: fs})
	if r.err != nil || r.code != 0 {
		t.Fatalf("code %d, err %v", r.code, r.err)
	}
	data, err := fs.ReadFile("/tmp/test.db")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("SQLite format 3\x00")) {
		t.Errorf("the guest's database is not visible to the host: %q", data[:16])
	}
}

type hostImpl struct {
	t      *testing.T
	logged string
	fail   error
}

func (h *hostImpl) HostAdd(_ *emscripten.Module, a, b int32) (int32, error) { return a + b, nil }

func (h *hostImpl) HostScale(_ *emscripten.Module, v float64, f float32, n int64) (float64, error) {
	return v * float64(f) * float64(n), nil
}

func (h *hostImpl) HostLog(m *emscripten.Module, s, n int32) error {
	h.logged = string(m.Memory()[s : s+n])
	return nil
}

func (h *hostImpl) HostReenter(m *emscripten.Module, v int32) (int32, error) {
	if h.fail != nil {
		return 0, h.fail
	}
	out, err := m.Call("guest_double", uint64(uint32(v)))
	if err != nil {
		return 0, err
	}
	return int32(out[0]), nil
}

func hostGuest(h *hostImpl) instantiate {
	return func(s *rt.Store, c *emscripten.Config) (*emscripten.Module, error) {
		return instantiateHostcall(s, c, h)
	}
}

func TestHostFunctions(t *testing.T) {
	h := &hostImpl{t: t}
	r := run(t, hostGuest(h), emscripten.Config{})
	if r.err != nil {
		t.Fatal(r.err)
	}
	if want := "add=42\nscale=9.00\nreenter=42\n"; r.stdout != want {
		t.Errorf("stdout = %q, want %q", r.stdout, want)
	}
	if h.logged != "from guest" {
		t.Errorf("logged %q", h.logged)
	}
}

func TestHostError(t *testing.T) {
	boom := errors.New("boom")
	r := run(t, hostGuest(&hostImpl{t: t, fail: boom}), emscripten.Config{})
	if !errors.Is(r.err, boom) {
		t.Errorf("err = %v", r.err)
	}
}

func TestFaults(t *testing.T) {
	var abort *emscripten.AbortError
	var trap *rt.TrapError
	for name, target := range map[string]any{"abort": &abort, "assert": &abort, "memory": &trap, "stack": &trap, "indirect": &trap} {
		t.Run(name, func(t *testing.T) {
			r := run(t, instantiateFaults, emscripten.Config{Args: []string{name}})
			if r.err == nil || !errors.As(r.err, target) {
				t.Fatalf("err = %v (%T)", r.err, r.err)
			}
			if !strings.HasPrefix(r.stdout, "started") {
				t.Errorf("stdout = %q", r.stdout)
			}
		})
	}
}

func TestSetjmp(t *testing.T) { compare(t, instantiateSjlj, "sjlj") }

func TestExceptions(t *testing.T) {
	r := compare(t, instantiateEh, "eh")
	if r.stderr != "" {
		t.Errorf("stderr = %q", r.stderr)
	}
}
