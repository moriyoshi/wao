package link

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/moriyoshi/wao/wasm"
)

// Input is one object or archive.
type Input struct {
	Name string
	Data []byte
}

// Options sets a program's layout and exports.
type Options struct {
	// Exports lists functions that must be defined and are exported.
	Exports []string
	// StackSize is the shadow stack size in bytes.
	StackSize uint32
	// InitialHeap is the heap available without growing memory.
	InitialHeap uint32
	// MaxMemory bounds linear memory, in bytes.
	MaxMemory uint32
}

// Defaults match emcc, except that memory may grow.
const (
	DefaultStackSize   = 64 << 10
	DefaultInitialHeap = 16 << 20
	DefaultMaxMemory   = 2 << 30

	pageSize   = 1 << 16
	globalBase = 1024
	tableBase  = 1
)

// Functions the Emscripten runtime needs when they are available, and ones it
// uses only if the program already contains them.
var (
	runtimeExports  = []string{"_emscripten_stack_alloc", "_emscripten_stack_restore", "emscripten_stack_get_current"}
	optionalExports = []string{"main", "__main_argc_argv", "fflush", "__funcs_on_exit"}
)

// glueDeps gives, for an import the runtime implements, the guest functions
// that implementation calls, as the __deps of Emscripten's JavaScript
// libraries do. A name ending in * covers a family.
var glueDeps = map[string][]string{
	"invoke_*":                        {"setThrew"},
	"_emscripten_throw_longjmp":       {"setThrew"},
	"emscripten_longjmp":              {"setThrew"},
	"__cxa_throw":                     {"__cxa_increment_exception_refcount"},
	"__cxa_rethrow":                   {"__cxa_increment_exception_refcount"},
	"__cxa_rethrow_primary_exception": {"__cxa_increment_exception_refcount"},
	"__cxa_current_primary_exception": {"__cxa_increment_exception_refcount"},
	"__cxa_begin_catch":               {"__cxa_get_exception_ptr"},
	"__cxa_end_catch":                 {"__cxa_decrement_exception_refcount", "setThrew"},
	"__cxa_find_matching_catch_*":     {"__cxa_can_catch", "_emscripten_tempret_set"},
}

func depsOf(name string) []string {
	if deps, ok := glueDeps[name]; ok {
		return deps
	}
	for pattern, deps := range glueDeps {
		if prefix, ok := strings.CutSuffix(pattern, "*"); ok && strings.HasPrefix(name, prefix) {
			return deps
		}
	}
	return nil
}

const callCtors = "__wasm_call_ctors"

// symbol is a resolved symbol. Local symbols have one per definition; global
// ones are shared by name.
type symbol struct {
	name    string
	kind    byte
	file    *object    // defining object; nil if undefined or synthetic
	def     *objSymbol // its definition
	defined bool
	weakDef bool
	// strong says a reference is not weak.
	strong       bool
	referenced   bool
	synthetic    bool
	address      uint32 // synthetic data symbols
	importModule string
	importName   string
	sig          *wasm.FuncType
	sigFile      string
	// Symbols with no-strip or export flags, in objects that were loaded.
	exported bool
	live     bool
	// funcIndex is a function's output index, or a table entry's slot in
	// tableSlot.
	funcIndex   uint32
	indexed     bool
	tableSlot   uint32
	globalIndex uint32
}

type linker struct {
	opt     Options
	globals map[string]*symbol
	lazy    map[string]*lazyMember
	files   []*object
	comdats map[string]bool
	errs    []error

	types     []wasm.FuncType
	typeIndex map[string]uint32
	voidType  uint32

	imports   []*symbol
	functions []*function
	stubs     map[string]uint32 // trap stub by type
	stubTypes []uint32
	callCtors *symbol
	ctorIndex uint32
	table     []*symbol
	outGlobal []outGlobal
	segments  []*outSegment
	bySegment map[string]*outSegment
	exports   []outExport
	stack     *symbol
	dataEnd   uint32
	// glue holds functions the runtime's own implementations call.
	glue map[string]bool
}

type lazyMember struct {
	archive string
	member  *member
	loaded  bool
}

type outGlobal struct {
	typ     wasm.ValType
	mutable bool
	init    int32
}

type outSegment struct {
	name    string
	align   uint32
	address uint32
	size    uint32
	inputs  []*segment
}

type outExport struct {
	name  string
	kind  byte
	index uint32
}

func (l *linker) errorf(format string, args ...any) {
	l.errs = append(l.errs, fmt.Errorf(format, args...))
}

// Link produces a fully linked module.
func Link(inputs []Input, opt Options) ([]byte, error) {
	if opt.StackSize == 0 {
		opt.StackSize = DefaultStackSize
	}
	if opt.InitialHeap == 0 {
		opt.InitialHeap = DefaultInitialHeap
	}
	if opt.MaxMemory == 0 {
		opt.MaxMemory = DefaultMaxMemory
	}
	l := &linker{opt: opt, globals: map[string]*symbol{}, lazy: map[string]*lazyMember{}, comdats: map[string]bool{}, glue: map[string]bool{},
		typeIndex: map[string]uint32{}, stubs: map[string]uint32{}, bySegment: map[string]*outSegment{}}
	l.defineSynthetic()
	for i := range inputs {
		if err := l.addInput(&inputs[i]); err != nil {
			return nil, err
		}
	}
	if err := l.pullMembers(); err != nil {
		return nil, err
	}
	l.fetchRuntimeExports()
	if err := l.pullMembers(); err != nil {
		return nil, err
	}
	if err := l.fetchGlueDeps(); err != nil {
		return nil, err
	}
	l.checkExports()
	if len(l.errs) != 0 {
		return nil, errors.Join(l.errs...)
	}
	l.markLive()
	l.checkUndefined()
	if len(l.errs) != 0 {
		return nil, errors.Join(l.errs...)
	}
	l.layout()
	if len(l.errs) != 0 {
		return nil, errors.Join(l.errs...)
	}
	return l.emit(), nil
}

// synthetic data symbols the linker defines, resolved during layout.
var syntheticData = []string{"__data_end", "__heap_base", "__heap_end", "__dso_handle", "__global_base", "__stack_low", "__stack_high"}

func (l *linker) defineSynthetic() {
	for _, name := range syntheticData {
		l.globals[name] = &symbol{name: name, kind: kindData, defined: true, synthetic: true}
	}
	l.stack = &symbol{name: "__stack_pointer", kind: kindGlobal, defined: true, synthetic: true}
	l.globals[l.stack.name] = l.stack
	l.globals["__indirect_function_table"] = &symbol{name: "__indirect_function_table", kind: kindTable, defined: true, synthetic: true}
	l.callCtors = &symbol{name: callCtors, kind: kindFunction, defined: true, synthetic: true}
	l.globals[callCtors] = l.callCtors
}

func (l *linker) addInput(in *Input) error {
	switch {
	case IsArchive(in.Data):
		members, err := parseArchive(in.Name, in.Data)
		if err != nil {
			return err
		}
		for i := range members {
			if err := l.addLazy(in.Name, &members[i]); err != nil {
				return err
			}
		}
		return nil
	case strings.HasPrefix(string(in.Data[:min(len(in.Data), 8)]), "!<thin>"):
		return fmt.Errorf("%s: %w", in.Name, errThin)
	}
	o, err := parseObject(in.Name, in.Data)
	if err != nil {
		return err
	}
	return l.addObject(o)
}

// addLazy indexes an archive member's definitions, without loading it. The
// first archive defining a name provides it.
func (l *linker) addLazy(archive string, m *member) error {
	o, err := parseObject(archive+"("+m.name+")", m.data)
	if err != nil {
		return err
	}
	entry := &lazyMember{archive: archive, member: m}
	for _, s := range o.symbols {
		if s.kind == kindSection || s.undefined() || s.local() {
			continue
		}
		if _, ok := l.lazy[s.name]; !ok {
			l.lazy[s.name] = entry
		}
	}
	return nil
}

// pullMembers loads archive members until no undefined reference has one.
func (l *linker) pullMembers() error {
	for {
		progress := false
		names := make([]string, 0, len(l.globals))
		for name := range l.globals {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			s := l.globals[name]
			if s.defined || !s.strong {
				continue
			}
			lazy := l.lazy[name]
			if lazy == nil || lazy.loaded {
				continue
			}
			if err := l.load(lazy); err != nil {
				return err
			}
			progress = true
		}
		if !progress {
			return nil
		}
	}
}

func (l *linker) load(lazy *lazyMember) error {
	lazy.loaded = true
	o, err := parseObject(lazy.archive+"("+lazy.member.name+")", lazy.member.data)
	if err != nil {
		return err
	}
	return l.addObject(o)
}

// fetchRuntimeExports requests what the runtime calls, if an archive has it.
func (l *linker) fetchRuntimeExports() {
	for _, name := range runtimeExports {
		if _, ok := l.lazy[name]; ok {
			l.reference(name)
		}
	}
	for _, name := range l.opt.Exports {
		l.reference(name)
	}
}

// fetchGlueDeps requests what the runtime's implementations of the remaining
// undefined functions call back into, until that pulls in nothing new.
func (l *linker) fetchGlueDeps() error {
	for {
		var wanted []string
		for name, s := range l.globals {
			if s.defined || s.kind != kindFunction {
				continue
			}
			for _, dep := range depsOf(name) {
				if l.glue[dep] {
					continue
				}
				if t := l.globals[dep]; t != nil && t.defined {
					l.glue[dep] = true
					continue
				}
				if _, ok := l.lazy[dep]; ok {
					wanted = append(wanted, dep)
				}
			}
		}
		if len(wanted) == 0 {
			return nil
		}
		sort.Strings(wanted)
		for _, dep := range wanted {
			l.glue[dep] = true
			l.reference(dep)
		}
		if err := l.pullMembers(); err != nil {
			return err
		}
	}
}

// roots returns the names kept and exported whatever references them.
func (l *linker) roots() []string {
	names := append(append(append([]string{callCtors}, runtimeExports...), optionalExports...), l.opt.Exports...)
	glue := make([]string, 0, len(l.glue))
	for name := range l.glue {
		glue = append(glue, name)
	}
	sort.Strings(glue)
	return append(names, glue...)
}

func (l *linker) reference(name string) {
	s := l.globals[name]
	if s == nil {
		s = &symbol{name: name, kind: kindFunction}
		l.globals[name] = s
	}
	s.strong = true
}

func (l *linker) addObject(o *object) error {
	if o.hasTags {
		return &ParseError{o.name, "Wasm exceptions are not supported; build without -fwasm-exceptions"}
	}
	l.files = append(l.files, o)
	// Only the first object carrying a COMDAT group keeps its contents.
	for _, c := range o.comdats {
		if !l.comdats[c.name] {
			l.comdats[c.name] = true
			continue
		}
		for _, e := range c.entries {
			switch e[0] {
			case 0:
				o.segments[e[1]].dead = true
			case 1:
				if e[1] >= o.importedFuncs {
					o.functions[e[1]-o.importedFuncs].dead = true
				}
			}
		}
	}
	o.resolved = make([]*symbol, len(o.symbols))
	for i, s := range o.symbols {
		if s.kind == kindSection {
			continue
		}
		if s.kind == kindTag {
			return &ParseError{o.name, "Wasm exceptions are not supported; build without -fwasm-exceptions"}
		}
		if s.flags&flagTLS != 0 {
			return &ParseError{o.name, fmt.Sprintf("thread-local symbol %s: threads are not supported", s.name)}
		}
		if s.flags&flagAbsolute != 0 {
			return &ParseError{o.name, fmt.Sprintf("absolute symbol %s is not supported", s.name)}
		}
		o.resolved[i] = l.resolve(o, s)
	}
	return nil
}

// discarded reports whether a definition went away with its COMDAT group.
func (o *object) discarded(s *objSymbol) bool {
	switch s.kind {
	case kindFunction:
		return s.index >= o.importedFuncs && o.functions[s.index-o.importedFuncs].dead
	case kindData:
		return o.segments[s.segment].dead
	}
	return false
}

func (l *linker) resolve(o *object, s *objSymbol) *symbol {
	defined := !s.undefined() && !o.discarded(s)
	if s.local() {
		sym := &symbol{name: s.name, kind: s.kind, defined: defined, file: o, def: s}
		if s.kind == kindFunction {
			sym.sig = o.signature(s.index)
		}
		return sym
	}
	sym := l.globals[s.name]
	if sym == nil {
		sym = &symbol{name: s.name, kind: s.kind}
		l.globals[s.name] = sym
	}
	if sym.kind != s.kind {
		// A request made before the symbol was seen assumes a function.
		if sym.defined || sym.referenced {
			l.errorf("%s: symbol %s has conflicting kinds", o.name, s.name)
			return sym
		}
		sym.kind = s.kind
	}
	if s.kind == kindTable && !sym.synthetic {
		l.errorf("%s: table %s is not supported; only the indirect function table can be used", o.name, s.name)
		return sym
	}
	if s.kind == kindFunction {
		sig := o.signature(s.index)
		if sym.sig != nil && !sameType(sym.sig, sig) && !sym.synthetic {
			l.errorf("function signature mismatch for %s: %s has %v, %s has %v", s.name, sym.sigFile, *sym.sig, o.name, *sig)
		}
		if sym.sig == nil {
			sym.sig, sym.sigFile = sig, o.name
		}
	}
	if s.flags&(flagExported|flagNoStrip) != 0 && defined {
		sym.exported = true
	}
	if !defined {
		if !s.weak() {
			sym.strong = true
		}
		sym.referenced = true
		if s.hasImport && sym.importName == "" {
			sym.importModule, sym.importName = s.importModule, s.importName
		}
		return sym
	}
	switch {
	case sym.synthetic:
		if !s.weak() {
			l.errorf("%s: symbol %s is reserved for the linker", o.name, s.name)
		}
	case !sym.defined:
		sym.defined, sym.file, sym.def, sym.weakDef = true, o, s, s.weak()
	case sym.weakDef && !s.weak():
		sym.file, sym.def, sym.weakDef = o, s, false
	case !sym.weakDef && !s.weak():
		l.errorf("duplicate symbol %s: defined in %s and %s", s.name, sym.file.name, o.name)
	}
	return sym
}

func sameType(a, b *wasm.FuncType) bool {
	return slices.Equal(a.Params, b.Params) && slices.Equal(a.Results, b.Results)
}

func (l *linker) checkExports() {
	for _, name := range l.opt.Exports {
		if s := l.globals[name]; s == nil || !s.defined || s.kind != kindFunction {
			l.errorf("exported function %s is not defined", name)
		}
	}
}

// markLive finds everything reachable from the exports and constructors, so
// unused library code and its imports drop out.
func (l *linker) markLive() {
	var queue []*symbol
	mark := func(s *symbol) {
		if s != nil && !s.live {
			s.live = true
			queue = append(queue, s)
		}
	}
	drain := func() {
		for len(queue) != 0 {
			s := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			if !s.defined || s.synthetic {
				continue
			}
			switch s.kind {
			case kindFunction:
				if s.def.index < s.file.importedFuncs {
					l.errorf("%s: defined function %s has an imported index", s.file.name, s.name)
					continue
				}
				f := s.file.functions[s.def.index-s.file.importedFuncs]
				if !f.live {
					f.live = true
					for _, r := range f.rels {
						if t := symbolOf(s.file, &r); t != nil {
							mark(t)
						}
					}
				}
			case kindData:
				seg := s.file.segments[s.def.segment]
				if !seg.live {
					seg.live = true
					for _, r := range seg.rels {
						if t := symbolOf(s.file, &r); t != nil {
							mark(t)
						}
					}
				}
			case kindGlobal:
				if s.def.index >= s.file.importedGlobal {
					s.file.globals[s.def.index-s.file.importedGlobal].live = true
				}
			}
		}
	}
	for _, s := range l.globals {
		if s.exported {
			mark(s)
		}
	}
	for _, name := range l.roots() {
		if s := l.globals[name]; s != nil && s.defined {
			mark(s)
		}
	}
	drain()
	for _, o := range l.files {
		for _, f := range o.initFuncs {
			mark(o.resolved[f.symbol])
		}
	}
	drain()
	// A retained local symbol is a root in the object that holds it.
	for _, o := range l.files {
		for i, s := range o.symbols {
			if s.kind != kindSection && s.local() && s.flags&flagNoStrip != 0 && !s.undefined() {
				mark(o.resolved[i])
			}
		}
	}
	drain()
}

// symbolOf returns a relocation's target, or nil for one naming a type.
func symbolOf(o *object, r *reloc) *symbol {
	if r.kind == relocTypeIndexLEB {
		return nil
	}
	return o.resolved[r.index]
}

// checkUndefined rejects undefined symbols that cannot become imports. A
// function left undefined is imported, and the Emscripten layer or the host
// provides it.
func (l *linker) checkUndefined() {
	names := make([]string, 0, len(l.globals))
	for name := range l.globals {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		s := l.globals[name]
		if !s.live || s.defined || !s.strong {
			continue
		}
		switch s.kind {
		case kindFunction:
		case kindData:
			l.errorf("undefined data symbol %s: a data symbol cannot be imported", name)
		default:
			l.errorf("undefined symbol %s of kind %d", name, s.kind)
		}
	}
	for _, o := range l.files {
		for _, s := range o.symbols {
			if s.kind == kindData && !s.undefined() && !o.discarded(s) && strings.HasPrefix(s.name, "__em_js__") && o.segments[s.segment].live {
				l.errorf("%s: %s is declared with EM_JS, which cannot run without a JavaScript engine", o.name, strings.TrimPrefix(s.name, "__em_js__"))
			}
		}
	}
}

func typeKey(t *wasm.FuncType) string {
	var b strings.Builder
	for _, v := range t.Params {
		b.WriteByte(byte(v))
	}
	b.WriteByte(0xff)
	for _, v := range t.Results {
		b.WriteByte(byte(v))
	}
	return b.String()
}

func (l *linker) internType(t *wasm.FuncType) uint32 {
	key := typeKey(t)
	if i, ok := l.typeIndex[key]; ok {
		return i
	}
	i := uint32(len(l.types))
	l.typeIndex[key] = i
	l.types = append(l.types, *t)
	return i
}

func outputSegmentName(name string) string {
	for _, prefix := range []string{".rodata", ".data", ".bss", ".tdata", ".tbss"} {
		if name == prefix || strings.HasPrefix(name, prefix+".") {
			return prefix
		}
	}
	return name
}

func isIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		letter := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if !letter && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func alignUp(v, align uint32) uint32 { return (v + align - 1) &^ (align - 1) }

func (l *linker) layout() {
	for _, o := range l.files {
		o.typeMap = make([]uint32, len(o.types))
		for i := range o.types {
			o.typeMap[i] = l.internType(&o.types[i])
		}
	}
	l.voidType = l.internType(&wasm.FuncType{})
	l.layoutData()
	if len(l.errs) != 0 {
		return
	}
	l.layoutFunctions()
	l.layoutTable()
	l.layoutGlobals()
	l.layoutExports()
}

func (l *linker) layoutData() {
	// Read-only data first, then writable data, with zeroed data last so
	// it costs nothing in the module.
	rank := func(name string) int {
		switch name {
		case ".rodata":
			return 0
		case ".data":
			return 2
		case ".bss":
			return 3
		}
		return 1
	}
	for _, o := range l.files {
		for _, seg := range o.segments {
			if !seg.live {
				continue
			}
			if seg.flags&segmentTLS != 0 {
				l.errorf("%s: thread-local data segment %s: threads are not supported", o.name, seg.name)
				continue
			}
			name := outputSegmentName(seg.name)
			out := l.bySegment[name]
			if out == nil {
				out = &outSegment{name: name}
				l.bySegment[name] = out
				l.segments = append(l.segments, out)
			}
			out.inputs = append(out.inputs, seg)
			seg.output = out
		}
	}
	sort.SliceStable(l.segments, func(i, j int) bool { return rank(l.segments[i].name) < rank(l.segments[j].name) })
	address := uint32(globalBase)
	for _, out := range l.segments {
		for _, seg := range out.inputs {
			out.align = max(out.align, seg.align)
		}
		address = alignUp(address, 1<<out.align)
		out.address = address
		for _, seg := range out.inputs {
			out.size = alignUp(out.size, 1<<seg.align)
			seg.offset = out.size
			if uint64(out.size)+uint64(len(seg.data)) > uint64(l.opt.MaxMemory) {
				l.errorf("data segment %s does not fit in memory", out.name)
				return
			}
			out.size += uint32(len(seg.data))
		}
		if uint64(address)+uint64(out.size) > uint64(l.opt.MaxMemory) {
			l.errorf("data segment %s does not fit in memory", out.name)
			return
		}
		address += out.size
	}
	l.dataEnd = address
	if end := uint64(l.dataEnd) + 16 + uint64(l.opt.StackSize) + 16 + uint64(l.opt.InitialHeap) + pageSize; end > uint64(l.opt.MaxMemory) {
		l.errorf("the program's data, stack and initial heap need %d bytes, more than the %d bytes of memory allowed", end, l.opt.MaxMemory)
		return
	}
	stackLow := alignUp(l.dataEnd, 16)
	stackHigh := stackLow + l.opt.StackSize
	heapBase := alignUp(stackHigh, 16)
	pages := alignUp(heapBase+l.opt.InitialHeap, pageSize) / pageSize
	values := map[string]uint32{"__data_end": l.dataEnd, "__heap_base": heapBase, "__heap_end": pages * pageSize,
		"__dso_handle": 0, "__global_base": globalBase, "__stack_low": stackLow, "__stack_high": stackHigh}
	for name, v := range values {
		l.globals[name].address = v
	}
	// __start_ and __stop_ bracket segments named like C identifiers.
	for _, out := range l.segments {
		if !isIdentifier(out.name) {
			continue
		}
		for prefix, v := range map[string]uint32{"__start_": out.address, "__stop_": out.address + out.size} {
			if s := l.globals[prefix+out.name]; s != nil && !s.defined {
				s.defined, s.synthetic, s.address = true, true, v
			}
		}
	}
}

func (l *linker) stubFor(t *wasm.FuncType, base uint32) uint32 {
	key := typeKey(t)
	if i, ok := l.stubs[key]; ok {
		return i
	}
	i := base + uint32(len(l.stubTypes))
	l.stubs[key] = i
	l.stubTypes = append(l.stubTypes, l.internType(t))
	return i
}

func (l *linker) layoutFunctions() {
	names := make([]string, 0, len(l.globals))
	for name := range l.globals {
		names = append(names, name)
	}
	sort.Strings(names)
	var weak []*symbol
	for _, name := range names {
		s := l.globals[name]
		if !s.live || s.kind != kindFunction || s.defined {
			continue
		}
		if !s.strong {
			weak = append(weak, s)
			continue
		}
		if s.sig == nil {
			l.errorf("undefined function %s has no signature", name)
			continue
		}
		s.funcIndex, s.indexed = uint32(len(l.imports)), true
		l.imports = append(l.imports, s)
	}
	next := uint32(len(l.imports))
	l.ctorIndex = next
	next++
	stubBase := next
	for _, s := range weak {
		if s.sig != nil {
			s.funcIndex, s.indexed = l.stubFor(s.sig, stubBase), true
		}
	}
	next += uint32(len(l.stubTypes))
	for _, o := range l.files {
		for _, f := range o.functions {
			if f.live {
				f.out = next
				next++
				l.functions = append(l.functions, f)
			}
		}
	}
}

// outIndex returns a function symbol's output index.
func (l *linker) outIndex(s *symbol) uint32 {
	if s == l.callCtors {
		return l.ctorIndex
	}
	if s.defined {
		return s.file.functions[s.def.index-s.file.importedFuncs].out
	}
	return s.funcIndex
}

func (l *linker) layoutTable() {
	slot := func(s *symbol) {
		if !s.defined && !s.strong {
			return // the address of a missing weak function is null
		}
		if s.tableSlot == 0 {
			l.table = append(l.table, s)
			s.tableSlot = tableBase + uint32(len(l.table)) - 1
		}
	}
	visit := func(o *object, rels []reloc) {
		for i := range rels {
			switch rels[i].kind {
			case relocTableIndexSLEB, relocTableIndexI32:
				slot(o.resolved[rels[i].index])
			}
		}
	}
	for _, o := range l.files {
		for _, f := range o.functions {
			if f.live {
				visit(o, f.rels)
			}
		}
		for _, seg := range o.segments {
			if seg.live {
				visit(o, seg.rels)
			}
		}
	}
}

func (l *linker) layoutGlobals() {
	stackHigh := l.globals["__stack_high"].address
	l.outGlobal = append(l.outGlobal, outGlobal{wasm.I32, true, int32(stackHigh)})
	l.stack.globalIndex = 0
	for _, o := range l.files {
		for _, g := range o.globals {
			if g.live {
				g.out = uint32(len(l.outGlobal))
				l.outGlobal = append(l.outGlobal, outGlobal{g.typ, g.mutable, g.init})
			}
		}
	}
}

func (l *linker) layoutExports() {
	seen := map[string]bool{}
	add := func(name string, s *symbol) {
		if !seen[name] && s.live && s.kind == kindFunction && (s.defined) {
			seen[name] = true
			l.exports = append(l.exports, outExport{name, 0, l.outIndex(s)})
		}
	}
	for _, name := range l.roots() {
		if s := l.globals[name]; s != nil {
			add(name, s)
		}
	}
	names := make([]string, 0, len(l.globals))
	for name, s := range l.globals {
		if s.exported {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		s := l.globals[name]
		exportName := name
		if s.kind == kindFunction && s.defined && !s.synthetic {
			if n, ok := s.file.exportNames[s.def.index]; ok {
				exportName = n
			}
		}
		add(exportName, s)
	}
}

// address returns a data symbol's final address.
func (l *linker) address(s *symbol) uint32 {
	if !s.defined {
		return 0 // a missing weak symbol is at null
	}
	if s.synthetic {
		return s.address
	}
	seg := s.file.segments[s.def.segment]
	return seg.output.address + seg.offset + s.def.offset
}

func (l *linker) globalIndex(o *object, s *symbol) uint32 {
	if s.synthetic {
		return s.globalIndex
	}
	if !s.defined {
		l.errorf("%s: undefined global %s", o.name, s.name)
		return 0
	}
	return s.file.globals[s.def.index-s.file.importedGlobal].out
}

func putULEB5(b []byte, v uint32) {
	for i := 0; i < 4; i++ {
		b[i] = byte(v&0x7f) | 0x80
		v >>= 7
	}
	b[4] = byte(v & 0x7f)
}

func putSLEB5(b []byte, v int32) {
	for i := 0; i < 4; i++ {
		b[i] = byte(v&0x7f) | 0x80
		v >>= 7
	}
	b[4] = byte(v & 0x7f)
}

// apply rewrites one relocation site in place; base is the bytes' offset in
// the section.
func (l *linker) apply(o *object, code []byte, base uint32, r *reloc) {
	at := r.offset - base
	if uint64(at)+1 > uint64(len(code)) {
		l.errorf("%s: relocation out of range", o.name)
		return
	}
	width := func(n uint32) []byte {
		if uint64(at)+uint64(n) > uint64(len(code)) {
			l.errorf("%s: relocation out of range", o.name)
			return make([]byte, n)
		}
		return code[at : at+n]
	}
	var s *symbol
	if r.kind != relocTypeIndexLEB {
		s = o.resolved[r.index]
	}
	switch r.kind {
	case relocFunctionIndexLEB:
		putULEB5(width(5), l.outIndex(s))
	case relocFunctionIndexI32:
		binary.LittleEndian.PutUint32(width(4), l.outIndex(s))
	case relocTableIndexSLEB:
		putSLEB5(width(5), int32(s.tableSlot))
	case relocTableIndexI32:
		binary.LittleEndian.PutUint32(width(4), s.tableSlot)
	case relocMemoryAddrLEB:
		putULEB5(width(5), uint32(int64(l.address(s))+int64(r.addend)))
	case relocMemoryAddrSLEB:
		putSLEB5(width(5), int32(int64(l.address(s))+int64(r.addend)))
	case relocMemoryAddrI32:
		binary.LittleEndian.PutUint32(width(4), uint32(int64(l.address(s))+int64(r.addend)))
	case relocTypeIndexLEB:
		putULEB5(width(5), o.typeMap[r.index])
	case relocGlobalIndexLEB:
		putULEB5(width(5), l.globalIndex(o, s))
	case relocGlobalIndexI32:
		binary.LittleEndian.PutUint32(width(4), l.globalIndex(o, s))
	case relocTableNumberLEB:
		putULEB5(width(5), 0)
	}
}

type encoder struct{ b []byte }

func (e *encoder) uleb(v uint32) {
	for v >= 0x80 {
		e.b = append(e.b, byte(v)|0x80)
		v >>= 7
	}
	e.b = append(e.b, byte(v))
}

func (e *encoder) sleb(v int32) {
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if (v == 0 && b&0x40 == 0) || (v == -1 && b&0x40 != 0) {
			e.b = append(e.b, b)
			return
		}
		e.b = append(e.b, b|0x80)
	}
}

func (e *encoder) name(s string) {
	e.uleb(uint32(len(s)))
	e.b = append(e.b, s...)
}

func (e *encoder) section(id byte, write func(*encoder)) {
	var payload encoder
	write(&payload)
	e.b = append(e.b, id)
	e.uleb(uint32(len(payload.b)))
	e.b = append(e.b, payload.b...)
}

func writeTypes(e *encoder, types []wasm.ValType) {
	e.uleb(uint32(len(types)))
	for _, t := range types {
		e.b = append(e.b, byte(t))
	}
}

func (l *linker) emit() []byte {
	// Relocate first: this can intern nothing new, but it can report errors.
	for _, f := range l.functions {
		for i := range f.rels {
			l.apply(f.file, f.body, f.start, &f.rels[i])
		}
	}
	for _, out := range l.segments {
		for _, seg := range out.inputs {
			for i := range seg.rels {
				l.apply(seg.file, seg.data, seg.start, &seg.rels[i])
			}
		}
	}
	e := &encoder{b: []byte("\x00asm\x01\x00\x00\x00")}
	e.section(sectionType, func(e *encoder) {
		e.uleb(uint32(len(l.types)))
		for i := range l.types {
			e.b = append(e.b, 0x60)
			writeTypes(e, l.types[i].Params)
			writeTypes(e, l.types[i].Results)
		}
	})
	if len(l.imports) != 0 {
		e.section(sectionImport, func(e *encoder) {
			e.uleb(uint32(len(l.imports)))
			for _, s := range l.imports {
				module, name := s.importModule, s.importName
				if name == "" {
					module, name = "env", s.name
				}
				e.name(module)
				e.name(name)
				e.b = append(e.b, importFunc)
				e.uleb(l.internType(s.sig))
			}
		})
	}
	e.section(sectionFunc, func(e *encoder) {
		e.uleb(1 + uint32(len(l.stubTypes)) + uint32(len(l.functions)))
		e.uleb(l.voidType)
		for _, t := range l.stubTypes {
			e.uleb(t)
		}
		for _, f := range l.functions {
			e.uleb(f.file.typeMap[f.typ])
		}
	})
	e.section(sectionTable, func(e *encoder) {
		size := uint32(len(l.table)) + tableBase
		e.uleb(1)
		e.b = append(e.b, 0x70, 0x01)
		e.uleb(size)
		e.uleb(size)
	})
	heapEnd := l.globals["__heap_end"].address
	e.section(sectionMemory, func(e *encoder) {
		pages := heapEnd / pageSize
		e.uleb(1)
		e.b = append(e.b, 0x01)
		e.uleb(pages)
		e.uleb(max(pages, l.opt.MaxMemory/pageSize))
	})
	e.section(sectionGlobal, func(e *encoder) {
		e.uleb(uint32(len(l.outGlobal)))
		for _, g := range l.outGlobal {
			mutable := byte(0)
			if g.mutable {
				mutable = 1
			}
			e.b = append(e.b, byte(g.typ), mutable, 0x41)
			e.sleb(g.init)
			e.b = append(e.b, 0x0b)
		}
	})
	e.section(sectionExport, func(e *encoder) {
		e.uleb(uint32(len(l.exports)) + 2)
		e.name("memory")
		e.b = append(e.b, importMemory, 0)
		e.name("__indirect_function_table")
		e.b = append(e.b, importTable, 0)
		for _, x := range l.exports {
			e.name(x.name)
			e.b = append(e.b, x.kind)
			e.uleb(x.index)
		}
	})
	if len(l.table) != 0 {
		e.section(9, func(e *encoder) {
			e.uleb(1)
			e.b = append(e.b, 0, 0x41)
			e.sleb(tableBase)
			e.b = append(e.b, 0x0b)
			e.uleb(uint32(len(l.table)))
			for _, s := range l.table {
				e.uleb(l.outIndex(s))
			}
		})
	}
	e.section(sectionCode, l.writeCode)
	e.section(sectionData, l.writeData)
	return e.b
}

func (l *linker) writeCode(e *encoder) {
	e.uleb(1 + uint32(len(l.stubTypes)) + uint32(len(l.functions)))
	var ctor encoder
	ctor.uleb(0)
	l.writeCtorCalls(&ctor)
	ctor.b = append(ctor.b, 0x0b)
	e.uleb(uint32(len(ctor.b)))
	e.b = append(e.b, ctor.b...)
	for range l.stubTypes {
		e.uleb(3)
		e.b = append(e.b, 0, 0x00, 0x0b) // no locals, unreachable, end
	}
	for _, f := range l.functions {
		e.uleb(uint32(len(f.body)))
		e.b = append(e.b, f.body...)
	}
}

func (l *linker) writeCtorCalls(e *encoder) {
	type ctor struct {
		priority uint32
		target   *symbol
		results  int
	}
	var ctors []ctor
	for _, o := range l.files {
		for _, f := range o.initFuncs {
			s := o.resolved[f.symbol]
			if s.defined && s.kind == kindFunction {
				ctors = append(ctors, ctor{f.priority, s, len(s.sig.Results)})
			}
		}
	}
	sort.SliceStable(ctors, func(i, j int) bool { return ctors[i].priority < ctors[j].priority })
	for _, c := range ctors {
		e.b = append(e.b, 0x10)
		e.uleb(l.outIndex(c.target))
		for i := 0; i < c.results; i++ {
			e.b = append(e.b, 0x1a)
		}
	}
}

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

func (l *linker) writeData(e *encoder) {
	type block struct {
		address uint32
		data    []byte
	}
	var blocks []block
	for _, out := range l.segments {
		data := make([]byte, out.size)
		for _, seg := range out.inputs {
			copy(data[seg.offset:], seg.data)
		}
		if !allZero(data) {
			blocks = append(blocks, block{out.address, data})
		}
	}
	e.uleb(uint32(len(blocks)))
	for _, b := range blocks {
		e.b = append(e.b, 0, 0x41)
		e.sleb(int32(b.address))
		e.b = append(e.b, 0x0b)
		e.uleb(uint32(len(b.data)))
		e.b = append(e.b, b.data...)
	}
}
