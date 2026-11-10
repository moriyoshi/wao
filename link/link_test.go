package link

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/moriyoshi/wao/wasm"
)

const fixtures = "../e2e/testdata/emscripten/"

func objectFile(t testing.TB, name string) Input {
	t.Helper()
	data, err := os.ReadFile(fixtures + "objects/" + name + ".o")
	if err != nil {
		t.Fatal(err)
	}
	return Input{Name: name + ".o", Data: data}
}

func library(t testing.TB, name string) Input {
	t.Helper()
	data, err := os.ReadFile(fixtures + "lib/" + name + ".a")
	if err != nil {
		t.Fatal(err)
	}
	return Input{Name: name + ".a", Data: data}
}

func libc(t testing.TB) []Input {
	return []Input{library(t, "libstubs"), library(t, "libc"), library(t, "libdlmalloc"), library(t, "libemcc"), library(t, "libbuiltins")}
}

func decoded(t *testing.T, data []byte) *wasm.Module {
	t.Helper()
	m, err := wasm.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	return m
}

func exportsOf(m *wasm.Module) map[string]bool {
	names := map[string]bool{}
	for i := range m.Exports {
		names[m.Exports[i].Name] = true
	}
	return names
}

func TestLinkProducesValidModule(t *testing.T) {
	data, err := Link(append([]Input{objectFile(t, "hello")}, libc(t)...), Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := decoded(t, data)
	if m.IsRelocatable() {
		t.Error("output still has a linking section")
	}
	exports := exportsOf(m)
	for _, name := range []string{"memory", "__indirect_function_table", callCtors, "__main_argc_argv", "_emscripten_stack_alloc"} {
		if !exports[name] {
			t.Errorf("missing export %s", name)
		}
	}
}

// TestLibraryCodeIsCollected checks that importing a large library does not
// bring in the imports of code nothing reaches.
func TestLibraryCodeIsCollected(t *testing.T) {
	data, err := Link(append([]Input{objectFile(t, "hello")}, libc(t)...), Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := decoded(t, data)
	for i := range m.Imports {
		if strings.HasPrefix(m.Imports[i].Name, "__syscall_") {
			t.Errorf("hello should not import %s", m.Imports[i].Name)
		}
	}
	if len(m.Funcs) > 200 {
		t.Errorf("%d functions kept", len(m.Funcs))
	}
}

func TestLayoutOptions(t *testing.T) {
	const stack, heap = 1 << 20, 1 << 24
	data, err := Link(append([]Input{objectFile(t, "hello")}, libc(t)...), Options{StackSize: stack, InitialHeap: heap, MaxMemory: 1 << 28})
	if err != nil {
		t.Fatal(err)
	}
	m := decoded(t, data)
	if !m.Memories[0].HasMax || m.Memories[0].Max != (1<<28)/pageSize {
		t.Errorf("memory limits %+v", m.Memories[0])
	}
	if size := m.Memories[0].Min * pageSize; size < stack+heap {
		t.Errorf("initial memory %d", size)
	}
	sp := m.Globals[0].Init.Bits
	if sp < stack || sp >= uint64(m.Memories[0].Min)*pageSize {
		t.Errorf("stack pointer starts at %d", sp)
	}
	if sp%16 != 0 {
		t.Errorf("stack pointer %d is misaligned", sp)
	}
}

func TestLinkErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		inputs []string
		opt    Options
		want   string
	}{
		"duplicate": {[]string{"dup_a", "dup_b"}, Options{}, "duplicate symbol duplicated"},
		"data":      {[]string{"undef_data"}, Options{}, "undefined data symbol missing_variable"},
		"signature": {[]string{"sig_a", "sig_b"}, Options{}, "function signature mismatch for conflicted"},
		"em_js":     {[]string{"emjs"}, Options{}, "js_add is declared with EM_JS"},
		"export":    {[]string{"hello"}, Options{Exports: []string{"nope"}}, "nope is not defined"},
	} {
		t.Run(name, func(t *testing.T) {
			var inputs []Input
			for _, n := range tc.inputs {
				inputs = append(inputs, objectFile(t, n))
			}
			_, err := Link(append(inputs, libc(t)...), tc.opt)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// TestUndefinedFunctionsBecomeImports is what lets the Emscripten layer or the
// host satisfy what no object defines.
func TestUndefinedFunctionsBecomeImports(t *testing.T) {
	data, err := Link(append([]Input{objectFile(t, "hostcall")}, libc(t)...), Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := decoded(t, data)
	found := map[string]string{}
	for i := range m.Imports {
		found[m.Imports[i].Name] = m.Imports[i].Module
	}
	if found["host_add"] != "env" || found["fd_write"] != "wasi_snapshot_preview1" {
		t.Errorf("imports: %v", found)
	}
}

func TestArchive(t *testing.T) {
	var ar []byte
	ar = append(ar, archiveMagic...)
	entry := func(name string, body string) {
		header := []byte(strings.Repeat(" ", 60))
		copy(header, name)
		copy(header[48:], strconv.Itoa(len(body)))
		copy(header[58:], "`\n")
		ar = append(ar, header...)
		ar = append(ar, body...)
		if len(body)%2 == 1 {
			ar = append(ar, '\n')
		}
	}
	entry("/", "index")
	entry("//", "a-very-long-member-name.o/\n")
	entry("short.o/", "odd")
	entry("/0", "even")
	members, err := parseArchive("t.a", ar)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 || members[0].name != "short.o" || string(members[0].data) != "odd" ||
		members[1].name != "a-very-long-member-name.o" || string(members[1].data) != "even" {
		t.Errorf("%+v", members)
	}
}

func TestRejectsThinArchives(t *testing.T) {
	_, err := Link([]Input{{Name: "t.a", Data: []byte("!<thin>\nrest")}}, Options{})
	if !errors.Is(err, errThin) {
		t.Errorf("err = %v", err)
	}
}

func TestLEBEncodings(t *testing.T) {
	for _, v := range []uint32{0, 1, 127, 128, 1 << 20, 1<<32 - 1} {
		b := make([]byte, 5)
		putULEB5(b, v)
		c := &cursor{data: b}
		if got := c.uleb(); got != v || c.pos != 5 {
			t.Errorf("uleb %d: %d at %d", v, got, c.pos)
		}
	}
	for _, v := range []int32{0, 1, -1, 63, 64, -64, -65, 1 << 30, -1 << 31, 1<<31 - 1} {
		b := make([]byte, 5)
		putSLEB5(b, v)
		c := &cursor{data: b}
		if got := c.sleb(); got != v || c.pos != 5 {
			t.Errorf("sleb %d: %d at %d", v, got, c.pos)
		}
	}
}

// mutate returns a damaged copy of an object.
func mutate(data []byte, seed int) []byte {
	out := append([]byte(nil), data...)
	x := uint32(seed)*2654435761 + 1
	next := func() uint32 {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		return x
	}
	for i := 0; i < 1+seed%6; i++ {
		at := 8 + int(next()%uint32(len(out)-8))
		switch next() % 3 {
		case 0:
			out[at] ^= byte(1 << (next() % 8))
		case 1:
			out[at] = byte(next())
		default:
			out[at] = 0xff
		}
	}
	return out[:len(out)-seed%7]
}

// TestDamagedObjects feeds corrupted real objects to the linker: every outcome
// is acceptable except a panic.
func TestDamagedObjects(t *testing.T) {
	names, err := filepath.Glob(fixtures + "objects/*.o")
	if err != nil || len(names) == 0 {
		t.Fatal(names, err)
	}
	for _, path := range names {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) > 64<<10 {
			continue
		}
		for seed := 0; seed < 300; seed++ {
			if out, err := Link([]Input{{Name: "damaged.o", Data: mutate(data, seed)}}, Options{}); err == nil {
				// A link that succeeds must still give the decoder
				// something it can reject cleanly.
				wasm.Decode(out)
			}
		}
	}
}

func FuzzLink(f *testing.F) {
	for _, name := range []string{"dup_a", "extra_1", "hostcall"} {
		f.Add(objectFile(f, name).Data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		Link([]Input{{Name: "fuzz.o", Data: data}}, Options{})
	})
}
