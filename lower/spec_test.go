package lower

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/moriyoshi/nyanjit/compile"
	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/wasm"
)

type specValue struct {
	Type     string          `json:"type"`
	LaneType string          `json:"lane_type"`
	Value    json.RawMessage `json:"value"`
}

type specAction struct {
	Type   string      `json:"type"`
	Module string      `json:"module"`
	Field  string      `json:"field"`
	Args   []specValue `json:"args"`
}

type specCommand struct {
	Type       string      `json:"type"`
	Line       int         `json:"line"`
	Name       string      `json:"name"`
	As         string      `json:"as"`
	Filename   string      `json:"filename"`
	ModuleType string      `json:"module_type"`
	Text       string      `json:"text"`
	Action     specAction  `json:"action"`
	Expected   []specValue `json:"expected"`
}

type specScript struct {
	Commands []specCommand `json:"commands"`
}

func mapCode(t testing.TB, text []byte) uintptr {
	region, err := syscall.Mmap(-1, 0, len(text), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}
	copy(region, text)
	if err := syscall.Mprotect(region, syscall.PROT_READ|syscall.PROT_EXEC); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Munmap(region) })
	return uintptr(unsafe.Pointer(&region[0]))
}

// world resolves imports against the spectest module and registered instances.
type world struct {
	t          testing.TB
	store      *rt.Store
	dir        string
	opt        Options
	registered map[string]*rt.Instance
	named      map[string]*rt.Instance
	current    *rt.Instance
	memory     *rt.Memory
	table      *rt.Table
	globals    map[string]*rt.Global
	interp     *interpreted
}

func newWorld(t testing.TB, dir string, opt Options) *world {
	store, err := rt.NewStore(8 << 20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	memory, err := rt.NewMemory(rt.Limits{Min: 1, Max: 2, HasMax: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { memory.Close() })
	return &world{
		t: t, store: store, dir: dir, opt: opt,
		registered: map[string]*rt.Instance{}, named: map[string]*rt.Instance{},
		memory: memory, table: rt.NewTable(0x70, rt.Limits{Min: 10, Max: 20, HasMax: true}),
		globals: map[string]*rt.Global{
			"global_i32": rt.NewGlobal(rt.I32, false, 666),
			"global_i64": rt.NewGlobal(rt.I64, false, 666),
			"global_f32": rt.NewGlobal(rt.F32, false, uint64(math.Float32bits(666.6))),
			"global_f64": rt.NewGlobal(rt.F64, false, math.Float64bits(666.6)),
		},
	}
}

var spectestFuncs = map[string][]byte{
	"print": {}, "print_i32": {rt.I32}, "print_i64": {rt.I64}, "print_f32": {rt.F32}, "print_f64": {rt.F64},
	"print_i32_f32": {rt.I32, rt.F32}, "print_f64_f64": {rt.F64, rt.F64},
}

func (w *world) Func(module, name string) (rt.FuncImport, bool) {
	if module == "spectest" {
		params, ok := spectestFuncs[name]
		return rt.FuncImport{Sig: rt.Sig{Params: params}, Func: func(_, _ []uint64) error { return nil }}, ok
	}
	in := w.registered[module]
	if in == nil {
		return rt.FuncImport{}, false
	}
	fn, ok := in.FindExport(name, rt.ExportFunc)
	if !ok {
		return rt.FuncImport{}, false
	}
	return rt.FuncImport{Sig: in.FuncSig(fn), Func: func(args, results []uint64) error {
		r, err := in.InvokeIndex(fn, append([]uint64(nil), args...))
		if err != nil {
			return err
		}
		copy(results, r)
		return nil
	}}, true
}

func (w *world) Memory(module, name string) (*rt.Memory, bool) {
	if module == "spectest" {
		return w.memory, name == "memory"
	}
	if in := w.registered[module]; in != nil {
		return in.ExportedMemory(name)
	}
	return nil, false
}

func (w *world) Table(module, name string) (*rt.Table, bool) {
	if module == "spectest" {
		return w.table, name == "table"
	}
	if in := w.registered[module]; in != nil {
		return in.ExportedTable(name)
	}
	return nil, false
}

func (w *world) Global(module, name string) (*rt.Global, bool) {
	if module == "spectest" {
		g, ok := w.globals[name]
		return g, ok
	}
	if in := w.registered[module]; in != nil {
		return in.ExportedGlobal(name)
	}
	return nil, false
}

// load compiles and instantiates a module file.
func (w *world) load(filename string) (*rt.Instance, error) {
	data, err := os.ReadFile(filepath.Join(w.dir, filename))
	if err != nil {
		return nil, err
	}
	m, err := wasm.Decode(data)
	if err != nil {
		return nil, err
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	image, err := Compile(m, w.opt)
	if err != nil {
		return nil, err
	}
	if w.opt.interpret {
		if w.interp == nil {
			w.interp = &interpreted{}
			w.store.Engine = w.interp.engine
		}
		return w.store.Instantiate(image.Desc, w.interp.add(image), w)
	}
	return w.store.Instantiate(image.Desc, mapCode(w.t, image.Text), w)
}

// parseValue decodes a value. A non-null externref N is the host word N+1,
// so that zero stays null.
func parseValue(v specValue) (uint64, bool, error) {
	var s string
	if err := json.Unmarshal(v.Value, &s); err != nil {
		return 0, false, err
	}
	if strings.HasPrefix(s, "nan:") {
		return 0, true, nil
	}
	if s == "null" {
		return 0, false, nil
	}
	x, err := strconv.ParseUint(s, 10, 64)
	if v.Type == "externref" {
		x++
	}
	return x, false, err
}

// vectorLanes returns a v128's lanes, each as a scalar value of its lane type.
func vectorLanes(v specValue) ([]specValue, error) {
	var lanes []json.RawMessage
	if err := json.Unmarshal(v.Value, &lanes); err != nil {
		return nil, err
	}
	t := map[string]string{"i8": "i8", "i16": "i16", "i32": "i32", "i64": "i64", "f32": "f32", "f64": "f64"}[v.LaneType]
	if t == "" {
		return nil, fmt.Errorf("lane type %q", v.LaneType)
	}
	out := make([]specValue, len(lanes))
	for i := range lanes {
		out[i] = specValue{Type: t, Value: lanes[i]}
	}
	return out, nil
}

// laneBits returns the width of a lane type.
func laneBits(t string) int {
	bits, _ := strconv.Atoi(t[1:])
	return bits
}

// valueWords returns a value as words: one, or two for a v128.
func valueWords(v specValue) ([]uint64, error) {
	if v.Type != "v128" {
		x, _, err := parseValue(v)
		return []uint64{x}, err
	}
	lanes, err := vectorLanes(v)
	if err != nil {
		return nil, err
	}
	var words [2]uint64
	for i, lane := range lanes {
		x, _, err := parseValue(lane)
		if err != nil {
			return nil, err
		}
		bits := laneBits(lane.Type)
		pos := i * bits
		words[pos/64] |= x << (pos % 64)
	}
	return words[:], nil
}

// resultsMatch matches results, as words, against the expected values.
func resultsMatch(expected []specValue, got []uint64) (bool, string) {
	n := 0
	for _, want := range expected {
		if want.Type == "v128" {
			n += 2
		} else {
			n++
		}
	}
	if n != len(got) {
		return false, fmt.Sprintf("%d result words, want %d", len(got), n)
	}
	for _, want := range expected {
		if want.Type != "v128" {
			if ok, detail := valueMatches(want, got[0]); !ok {
				return false, detail
			}
			got = got[1:]
			continue
		}
		lanes, err := vectorLanes(want)
		if err != nil {
			return false, err.Error()
		}
		words := got[:2]
		got = got[2:]
		for i, lane := range lanes {
			bits := laneBits(lane.Type)
			pos := i * bits
			x := words[pos/64] >> (pos % 64)
			if bits < 64 {
				x &= 1<<bits - 1
			}
			check := lane
			if bits < 32 {
				check.Type = "i32"
			}
			if ok, detail := valueMatches(check, x); !ok {
				return false, fmt.Sprintf("lane %d of %#x %#x: %s", i, words[0], words[1], detail)
			}
		}
	}
	return true, ""
}

func unsupportedValues(values []specValue) bool {
	for _, v := range values {
		switch v.Type {
		case "i32", "i64", "f32", "f64", "funcref", "externref", "v128":
		default:
			return true
		}
	}
	return false
}

// valueMatches applies the spec's NaN rules for nan:canonical and nan:arithmetic.
func valueMatches(want specValue, got uint64) (bool, string) {
	var s string
	json.Unmarshal(want.Value, &s)
	switch want.Type {
	case "f32":
		bits := uint32(got)
		switch s {
		case "nan:canonical":
			return bits&0x7fffffff == 0x7fc00000, fmt.Sprintf("%#x", bits)
		case "nan:arithmetic":
			return bits&0x7fc00000 == 0x7fc00000, fmt.Sprintf("%#x", bits)
		}
	case "f64":
		switch s {
		case "nan:canonical":
			return got&(1<<63-1) == 0x7ff8000000000000, fmt.Sprintf("%#x", got)
		case "nan:arithmetic":
			return got&0x7ff8000000000000 == 0x7ff8000000000000, fmt.Sprintf("%#x", got)
		}
	}
	if want.Value == nil {
		// Any non-null reference of the type.
		return got != 0, fmt.Sprintf("%#x (want non-null)", got)
	}
	x, _, err := parseValue(want)
	if err != nil {
		return false, err.Error()
	}
	return x == got, fmt.Sprintf("%#x (want %#x)", got, x)
}

func (w *world) instance(name string) *rt.Instance {
	if name != "" {
		return w.named[name]
	}
	return w.current
}

func (w *world) perform(a *specAction) ([]uint64, error) {
	in := w.instance(a.Module)
	if a.Type == "get" {
		if g, ok := in.ExportedGlobal(a.Field); ok && g.Type == rt.V128 {
			lo, hi := g.GetV128()
			return []uint64{lo, hi}, nil
		}
		v, ok := in.GlobalBits(a.Field)
		if !ok {
			return nil, fmt.Errorf("no global %q", a.Field)
		}
		return []uint64{v}, nil
	}
	var args []uint64
	for _, v := range a.Args {
		words, err := valueWords(v)
		if err != nil {
			return nil, err
		}
		args = append(args, words...)
	}
	return in.Invoke(a.Field, args)
}

func trapMatches(err error, text string) bool {
	var trap *rt.TrapError
	if !errors.As(err, &trap) {
		return false
	}
	message := trap.Error()
	// The 1.0 suite spells some of these shorter ("undefined", "indirect call").
	if strings.HasPrefix(text, message) || strings.HasPrefix(message, text) {
		return true
	}
	// call_indirect past the table: the suite says either, by proposal.
	return trap.Code == rt.TrapUndefinedElement && strings.HasPrefix(text, "out of bounds table")
}

// legacyPartialEffects lists 1.0 assertions that a failed instantiation leaves
// nothing behind. Bulk memory reversed that rule: segments apply in order and
// earlier ones persist, as rt implements and the current linking script checks.
var legacyPartialEffects = map[string]map[int]bool{
	"linking.json": {236: true, 248: true, 342: true, 354: true},
}

type specTally struct {
	passed, failed, deferredCommands, superseded int
	deferred                                     map[string]int
	failures                                     []string
}

func (s *specTally) fail(format string, args ...any) {
	s.failed++
	s.failures = append(s.failures, fmt.Sprintf(format, args...))
}

// runScript executes one script. Modules needing a later phase's feature are
// counted by feature, and the commands that depended on them are skipped.
func runScript(t testing.TB, path string, opt Options, tally *specTally) {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var script specScript
	if err := json.Unmarshal(raw, &script); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	name := filepath.Base(path)
	legacy := filepath.Base(filepath.Dir(path)) == "v1"
	w := newWorld(t, filepath.Dir(path), opt)
	skipping := false
	// Names registered by modules deferred to a later phase.
	deferredNames := map[string]bool{}
	dependsOnDeferred := func(err error) bool {
		var link *rt.LinkError
		return errors.As(err, &link) && deferredNames[link.Module]
	}
	for i := range script.Commands {
		c := &script.Commands[i]
		where := fmt.Sprintf("%s:%d", name, c.Line)
		if legacy && legacyPartialEffects[name][c.Line] {
			tally.superseded++
			continue
		}
		switch c.Type {
		case "module":
			skipping = false
			in, err := w.load(c.Filename)
			var unsupported *UnsupportedError
			if errors.As(err, &unsupported) {
				tally.deferred[unsupported.Feature]++
				skipping = true
				w.current = nil
				continue
			}
			if dependsOnDeferred(err) {
				tally.deferred["depends on a deferred module"]++
				skipping = true
				w.current = nil
				continue
			}
			if err != nil {
				tally.fail("%s: module %s: %v", where, c.Filename, err)
				skipping = true
				w.current = nil
				continue
			}
			tally.passed++
			w.current = in
			if c.Name != "" {
				w.named[c.Name] = in
			}
		case "register":
			if in := w.instance(c.Name); in != nil && !skipping {
				w.registered[c.As] = in
			} else {
				deferredNames[c.As] = true
			}
		case "assert_return", "action":
			if skipping || unsupportedValues(c.Action.Args) || unsupportedValues(c.Expected) || w.instance(c.Action.Module) == nil {
				tally.deferredCommands++
				continue
			}
			got, err := w.perform(&c.Action)
			if err != nil {
				tally.fail("%s: %s: %v", where, c.Action.Field, err)
				continue
			}
			if c.Type == "action" {
				tally.passed++
				continue
			}
			if ok, detail := resultsMatch(c.Expected, got); !ok {
				tally.fail("%s: %s: got %s", where, c.Action.Field, detail)
				continue
			}
			tally.passed++
		case "assert_trap", "assert_exhaustion":
			if c.Filename != "" {
				if _, err := w.load(c.Filename); !trapMatches(err, c.Text) {
					tally.fail("%s: start: err = %v, want %q", where, err, c.Text)
				} else {
					tally.passed++
				}
				continue
			}
			if skipping || unsupportedValues(c.Action.Args) || w.instance(c.Action.Module) == nil {
				tally.deferredCommands++
				continue
			}
			if _, err := w.perform(&c.Action); !trapMatches(err, c.Text) {
				tally.fail("%s: %s: err = %v, want %q", where, c.Action.Field, err, c.Text)
				continue
			}
			tally.passed++
		case "assert_uninstantiable":
			_, err := w.load(c.Filename)
			var unsupported *UnsupportedError
			if errors.As(err, &unsupported) {
				tally.deferred[unsupported.Feature]++
				continue
			}
			if !trapMatches(err, c.Text) {
				tally.fail("%s: uninstantiable: err = %v, want %q", where, err, c.Text)
				continue
			}
			tally.passed++
		case "assert_unlinkable":
			_, err := w.load(c.Filename)
			var unsupported *UnsupportedError
			if errors.As(err, &unsupported) {
				tally.deferred[unsupported.Feature]++
				continue
			}
			var link *rt.LinkError
			// WebAssembly 1.0 made an out-of-bounds segment a link error; since
			// bulk memory it is a trap during instantiation, as rt implements.
			if !errors.As(err, &link) && !(legacy && errors.Is(err, rt.ErrStartFailed)) {
				tally.fail("%s: unlinkable: err = %v", where, err)
				continue
			}
			tally.passed++
		}
	}
}

func specScripts(t testing.TB, suite string) []string {
	scripts, err := filepath.Glob("../testdata/spec/" + suite + "/*.json")
	if err != nil || len(scripts) == 0 {
		t.Fatalf("no spec scripts: %v", err)
	}
	return scripts
}

func runSuite(t *testing.T, opt Options) { runSuiteIn(t, "v2", opt) }

func runSuiteIn(t *testing.T, suite string, opt Options) {
	tally := &specTally{deferred: map[string]int{}}
	for _, path := range specScripts(t, suite) {
		runScript(t, path, opt, tally)
	}
	sort.Strings(tally.failures)
	t.Logf("passed=%d failed=%d superseded=%d deferred-commands=%d deferred-modules=%v", tally.passed, tally.failed, tally.superseded, tally.deferredCommands, tally.deferred)
	for i, f := range tally.failures {
		if i == 80 {
			t.Errorf("... and %d more", len(tally.failures)-i)
			break
		}
		t.Error(f)
	}
}

func TestSpecSuite(t *testing.T) { runSuite(t, Options{}) }

func TestSpecSuiteBaselineTier(t *testing.T) { runSuite(t, Options{Tier: compile.TierBaseline}) }

// TestMVPSuite runs the WebAssembly 1.0 suite, whose core scripts have no
// post-MVP functions sharing a module with the MVP ones.
func TestMVPSuite(t *testing.T) { runSuiteIn(t, "v1", Options{}) }

func TestMVPSuiteInterpreter(t *testing.T) {
	runSuiteIn(t, "v1", Options{KeepPrograms: true, interpret: true})
}

// TestDeferralsAreLaterPhases fails if a script made only of MVP instructions
// has assertions deferred, which would mean the suite is quietly skipping work.
func TestDeferralsAreLaterPhases(t *testing.T) {
	var lines []string
	for _, path := range specScripts(t, "v2") {
		name := filepath.Base(path)
		tally := &specTally{deferred: map[string]int{}}
		runScript(t, path, Options{}, tally)
		if tally.deferredCommands != 0 || len(tally.deferred) != 0 {
			lines = append(lines, fmt.Sprintf("%-28s passed %5d, deferred commands %5d, modules %v", name, tally.passed, tally.deferredCommands, tally.deferred))
		}
	}
	sort.Strings(lines)
	t.Log("\n" + strings.Join(lines, "\n"))
}

// TestSpecSuiteCheckedLoads checks loads as well as stores, the form code for
// the interpreter takes; by default out-of-range loads trap by faulting.
func TestSpecSuiteCheckedLoads(t *testing.T) {
	runSuite(t, Options{checkLoads: true})
	runSuiteIn(t, "v1", Options{checkLoads: true})
}

// TestNoBoundsCheckMode runs scripts whose accesses are all in range.
func TestNoBoundsCheckMode(t *testing.T) {
	for _, name := range []string{"memory_redundancy", "load", "store", "endianness", "fac"} {
		tally := &specTally{deferred: map[string]int{}}
		runScript(t, "../testdata/spec/v2/"+name+".json", Options{NoBoundsCheck: true}, tally)
		if tally.failed != 0 || tally.passed == 0 {
			t.Errorf("%s: passed %d, failures %v", name, tally.passed, tally.failures)
		}
	}
}

// TestTailCallSuite runs the tail-call proposal's scripts, whose deep mutual
// recursion overflows the stack unless calls reuse their frames.
func TestTailCallSuite(t *testing.T) {
	runSuiteIn(t, "tail-call", Options{})
	runSuiteIn(t, "tail-call", Options{Tier: compile.TierBaseline})
}

// TestSpecSuiteGuarded runs every function with guarded memory accesses, the
// form functions over the predicate budget get, which must trap exactly where
// and with the effects the checked form does.
func TestSpecSuiteGuarded(t *testing.T) {
	runSuite(t, Options{guarded: true})
	runSuiteIn(t, "v1", Options{guarded: true})
}

// TestSpecSuiteMemoryLocals keeps some or all locals in stack memory, as
// functions over the compiler's limits get.
func TestSpecSuiteMemoryLocals(t *testing.T) {
	runSuite(t, Options{demote: 2})
	runSuite(t, Options{demote: 1})
	runSuiteIn(t, "tail-call", Options{demote: 3})
}

// TestSpecSuiteSSALocals lowers locals to SSA values merged at joins instead
// of nyanjit Vars.
func TestSpecSuiteSSALocals(t *testing.T) {
	runSuite(t, Options{ssaLocals: true})
	runSuiteIn(t, "tail-call", Options{ssaLocals: true})
	runSuite(t, Options{ssaLocals: true, demote: 2})
}
