package rt

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"
)

const (
	pageSize = 1 << 16
	// memoryReservation covers every address a 32-bit base plus 32-bit offset
	// can reach, plus an access width, so a stray access in unchecked mode
	// faults instead of landing in the Go heap. Base addresses never move.
	memoryReservation = 8<<30 + pageSize
	maxPages          = 1 << 16
)

// Value kinds, as in the Wasm binary format.
const (
	I32 byte = 0x7f
	I64 byte = 0x7e
	F32 byte = 0x7d
	F64 byte = 0x7c
	// Reference values are 64-bit words, and zero is null. A funcref is the
	// address of a function's object (see TableEntry); an externref is an
	// opaque word the host chooses.
	FuncRef   byte = 0x70
	ExternRef byte = 0x6f
	// A v128 is two 64-bit words, low first. It takes two entries in a Sig,
	// both V128, and two in argument and result lists.
	V128 byte = 0x7b
)

// Sig is a function signature.
type Sig struct {
	Params, Results []byte
}

func (s *Sig) key() string { return string(s.Params) + "\xff" + string(s.Results) }

var signatures = struct {
	sync.Mutex
	ids  map[string]uint32
	sigs []Sig // by identifier minus one
}{ids: map[string]uint32{}}

// canonicalSig gives structurally equal signatures the same identifier.
func canonicalSig(s *Sig) uint32 {
	signatures.Lock()
	defer signatures.Unlock()
	key := s.key()
	id, ok := signatures.ids[key]
	if !ok {
		signatures.sigs = append(signatures.sigs, Sig{Params: append([]byte(nil), s.Params...), Results: append([]byte(nil), s.Results...)})
		id = uint32(len(signatures.sigs))
		signatures.ids[key] = id
	}
	return id
}

// sigOfID returns the signature with a canonical identifier.
func sigOfID(id uint32) *Sig {
	signatures.Lock()
	defer signatures.Unlock()
	if id == 0 || int(id) > len(signatures.sigs) {
		return nil
	}
	return &signatures.sigs[id-1]
}

// Limits bounds a memory or table.
type Limits struct {
	Min, Max uint32
	HasMax   bool
}

// ConstKind selects a constant initializer's form.
type ConstKind byte

const (
	ConstValue ConstKind = iota
	ConstGlobal
	ConstFunc
	ConstNull
)

// Const is a constant initializer.
type Const struct {
	Kind  ConstKind
	Bits  uint64
	Hi    uint64 // a v128's high word
	Index uint32
}

// ImportDesc names an import. Sig is the type index of a function import.
type ImportDesc struct {
	Module, Name string
	Sig          uint32
}

// GlobalDesc describes a global in the index space; imported ones come first.
type GlobalDesc struct {
	Import  *ImportDesc
	Type    byte
	Mutable bool
	Init    Const
}

// TableDesc describes a table in the index space.
type TableDesc struct {
	Import *ImportDesc
	Elem   byte
	Limits Limits
}

// MemoryDesc describes the memory.
type MemoryDesc struct {
	Import *ImportDesc
	Limits Limits
}

// SegmentMode says when a segment is applied.
type SegmentMode byte

const (
	SegmentActive SegmentMode = iota
	SegmentPassive
	SegmentDeclarative
)

// ElemDesc is an element segment. Table and Offset apply to active ones.
type ElemDesc struct {
	Mode   SegmentMode
	Type   byte
	Table  uint32
	Offset Const
	Init   []Const
}

// DataDesc is a data segment. Offset applies to active ones.
type DataDesc struct {
	Mode   SegmentMode
	Offset Const
	Bytes  []byte
}

// ExportKind classifies exports.
type ExportKind byte

const (
	ExportFunc ExportKind = iota
	ExportTable
	ExportMemory
	ExportGlobal
)

// ExportDesc is one export.
type ExportDesc struct {
	Name  string
	Kind  ExportKind
	Index uint32
}

// ModuleDesc is everything instantiation needs. It holds no compiler types,
// so programs can link rt without the compiler.
type ModuleDesc struct {
	Sigs []Sig
	// FuncOffsets gives each function's image offset, imports' thunks first.
	FuncOffsets []uint32
	FuncTypes   []uint32
	Imports     []ImportDesc // function imports
	Memory      *MemoryDesc
	Tables      []TableDesc
	Globals     []GlobalDesc
	Elems       []ElemDesc
	Data        []DataDesc
	Exports     []ExportDesc
	Start       int // function index, or -1
	Slots       int
	RegArgs     int
	// BrTables is read-only data for large br_table instructions.
	BrTables []byte
	// Custom holds the custom sections a runtime library reads.
	Custom []CustomDesc
}

// CustomDesc is a custom section kept for the runtime.
type CustomDesc struct {
	Name string
	Data []byte
}

// CustomSection returns the data of the named custom section.
func (d *ModuleDesc) CustomSection(name string) ([]byte, bool) {
	for i := range d.Custom {
		if d.Custom[i].Name == name {
			return d.Custom[i].Data, true
		}
	}
	return nil, false
}

type module struct {
	desc *ModuleDesc
}

// Memory is a linear memory. Its base never moves.
type Memory struct {
	Pages  uint32
	Limits Limits
	region []byte
	owners []*Context
	// fault is the reservation's entry in the fault table.
	fault int
}

// Base returns the memory's start address.
func (m *Memory) Base() uintptr { return uintptr(unsafe.Pointer(unsafe.SliceData(m.region))) }

// Bytes returns the accessible memory.
func (m *Memory) Bytes() []byte { return m.region[:uint64(m.Pages)*pageSize] }

// NewMemory reserves address space and commits the minimum size.
func NewMemory(limits Limits) (*Memory, error) {
	if !native {
		return nil, ErrUnsupportedPlatform
	}
	region, err := reserve(memoryReservation)
	if err != nil {
		return nil, err
	}
	m := &Memory{Limits: limits, region: region}
	if limits.Min != 0 {
		if err := commit(region[:uint64(limits.Min)*pageSize]); err != nil {
			unmap(region)
			return nil, err
		}
	}
	base := m.Base()
	if m.fault, err = addFaultRange(base, base+uintptr(len(region)), 0); err != nil {
		unmap(region)
		return nil, err
	}
	m.Pages = limits.Min
	return m, nil
}

// Grow adds pages and returns the old size, or -1 if it cannot.
func (m *Memory) Grow(delta uint32) int32 {
	old := m.Pages
	bound := uint64(maxPages)
	if m.Limits.HasMax && uint64(m.Limits.Max) < bound {
		bound = uint64(m.Limits.Max)
	}
	next := uint64(old) + uint64(delta)
	if next > bound {
		return -1
	}
	if delta != 0 {
		if err := commit(m.region[uint64(old)*pageSize : next*pageSize]); err != nil {
			return -1
		}
		m.Pages = uint32(next)
		for _, c := range m.owners {
			c.MemSize = uintptr(next * pageSize)
		}
	}
	return int32(old)
}

// copyWithin implements memory.copy. Checks happen before any byte moves, so a
// failed copy has no effect, even in unchecked builds.
func (m *Memory) copyWithin(dst, src, n uintptr) error {
	size := uintptr(uint64(m.Pages) * pageSize)
	if dst+n > size || src+n > size {
		return &TrapError{Code: TrapMemoryOutOfBounds}
	}
	copy(m.region[dst:dst+n], m.region[src:src+n])
	return nil
}

// fill implements memory.fill.
func (m *Memory) fill(dst uintptr, value byte, n uintptr) error {
	if dst+n > uintptr(uint64(m.Pages)*pageSize) {
		return &TrapError{Code: TrapMemoryOutOfBounds}
	}
	region := m.region[dst : dst+n]
	for i := range region {
		region[i] = value
	}
	return nil
}

// Close releases the memory.
func (m *Memory) Close() error {
	if m.region == nil {
		return nil
	}
	region := m.region
	m.region = nil
	removeFaultRange(m.fault)
	return unmap(region)
}

// Global is a global cell that can be shared between instances. A cell is
// two words, which a v128 fills.
type Global struct {
	Type    byte
	Mutable bool
	cell    *uint64
}

// NewGlobal returns a global holding value, or a v128 global holding value in
// its low word. A funcref global made by the host starts null, since only a
// store can vouch for a reference.
func NewGlobal(t byte, mutable bool, value uint64) *Global {
	if t == FuncRef && value != 0 {
		panic("rt: a host-created funcref global must start null")
	}
	cell := &[2]uint64{value}
	return &Global{Type: t, Mutable: mutable, cell: &cell[0]}
}

// Get returns the global's bits, or a v128 global's low word.
func (g *Global) Get() uint64 { return *g.cell }

// GetV128 returns a v128 global's words.
func (g *Global) GetV128() (lo, hi uint64) { return g.words()[0], g.words()[1] }

// SetV128 replaces a v128 global's words.
func (g *Global) SetV128(lo, hi uint64) { *g.words() = [2]uint64{lo, hi} }

func (g *Global) words() *[2]uint64 { return (*[2]uint64)(unsafe.Pointer(g.cell)) }

// Set replaces the global's bits, for a host that owns it. A funcref global
// can only be cleared.
func (g *Global) Set(v uint64) {
	if g.Type == FuncRef && v != 0 {
		panic("rt: the host cannot store a funcref in a global")
	}
	*g.cell = v
}

// FuncImport is a Go implementation of an imported function. It may reuse args
// for results only after it has finished reading them.
type FuncImport struct {
	Sig  Sig
	Func func(args, results []uint64) error
}

// Imports supplies a module's imports.
type Imports interface {
	Func(module, name string) (FuncImport, bool)
	Memory(module, name string) (*Memory, bool)
	Table(module, name string) (*Table, bool)
	Global(module, name string) (*Global, bool)
}

// Binder is implemented by Imports that need the instance before any guest
// code or import runs.
type Binder interface {
	Bind(in *Instance)
}

// LinkError reports an import that is missing or has the wrong type.
type LinkError struct {
	Module, Name, Reason string
}

func (e *LinkError) Error() string {
	return fmt.Sprintf("link: %s.%s: %s", e.Module, e.Name, e.Reason)
}

// ErrStartFailed wraps a failure that happened after instantiation began.
var ErrStartFailed = errors.New("instantiation failed")

func limitsMatch(have, want Limits) bool {
	if have.Min < want.Min {
		return false
	}
	return !want.HasMax || (have.HasMax && have.Max <= want.Max)
}

func sameSig(a, b *Sig) bool { return a.key() == b.key() }

// Instantiate links and initializes a module whose code is at base.
func (s *Store) Instantiate(d *ModuleDesc, base uintptr, imports Imports) (*Instance, error) {
	if d.RegArgs != regArgs {
		return nil, fmt.Errorf("rt: code passes %d register arguments, not %d", d.RegArgs, regArgs)
	}
	funcs := make([]uintptr, len(d.FuncOffsets), len(d.FuncOffsets)+1)
	for i, off := range d.FuncOffsets {
		funcs[i] = base + uintptr(off)
	}
	in := s.newInstance(funcs, d.Slots)
	in.module = &module{desc: d}
	in.Host = (*Instance).callImport
	c := in.Ctx

	in.sigIDs = make([]uint32, len(d.Sigs)+1)
	for i := range d.Sigs {
		in.sigIDs[i] = canonicalSig(&d.Sigs[i])
	}
	c.SigIDs = uintptr(unsafe.Pointer(&in.sigIDs[0]))
	if len(funcs) != 0 {
		in.funcObjs = make([]TableEntry, len(funcs))
		for i := range funcs {
			o := &in.funcObjs[i]
			*o = TableEntry{Code: funcs[i], Ctx: uintptr(unsafe.Pointer(c)), Sig: in.sigIDs[d.FuncTypes[i]]}
			o.Ref = uintptr(unsafe.Pointer(o))
		}
		c.FuncRefs = uintptr(unsafe.Pointer(&in.funcObjs[0]))
	}
	if len(d.BrTables) != 0 {
		c.BrTables = uintptr(unsafe.Pointer(&d.BrTables[0]))
	}

	in.imports = make([]FuncImport, len(d.Imports))
	for i := range d.Imports {
		im := &d.Imports[i]
		f, ok := imports.Func(im.Module, im.Name)
		if !ok {
			return nil, &LinkError{im.Module, im.Name, "unknown import"}
		}
		if !sameSig(&f.Sig, &d.Sigs[im.Sig]) {
			return nil, &LinkError{im.Module, im.Name, "incompatible import type"}
		}
		in.imports[i] = f
	}

	if err := in.linkMemory(d, imports); err != nil {
		return nil, err
	}
	if err := in.linkGlobals(d, imports); err != nil {
		return nil, err
	}
	if err := in.linkTables(d, imports); err != nil {
		return nil, err
	}
	if b, ok := imports.(Binder); ok {
		b.Bind(in)
	}
	// Applied in order: earlier segments' effects survive a later failure.
	// Only passive segments stay available to the bulk instructions.
	in.elems = make([][]uint64, len(d.Elems))
	for i := range d.Elems {
		e := &d.Elems[i]
		refs := make([]uint64, len(e.Init))
		for j := range e.Init {
			refs[j] = in.constValue(&e.Init[j])
		}
		switch e.Mode {
		case SegmentPassive:
			in.elems[i] = refs
		case SegmentActive:
			offset := uint32(in.constValue(&e.Offset))
			if err := in.tables[e.Table].init(offset, refs); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrStartFailed, err)
			}
		}
	}
	in.data = make([][]byte, len(d.Data))
	for i := range d.Data {
		s := &d.Data[i]
		if s.Mode == SegmentPassive {
			in.data[i] = s.Bytes
			continue
		}
		if err := in.applyData(s); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrStartFailed, err)
		}
	}
	if d.Start >= 0 {
		var regs [7]uintptr
		if _, err := s.call(c, funcs[d.Start], &regs); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrStartFailed, err)
		}
	}
	return in, nil
}

func (in *Instance) linkMemory(d *ModuleDesc, imports Imports) error {
	if d.Memory == nil {
		return nil
	}
	if im := d.Memory.Import; im != nil {
		m, ok := imports.Memory(im.Module, im.Name)
		if !ok {
			return &LinkError{im.Module, im.Name, "unknown import"}
		}
		if !limitsMatch(Limits{Min: m.Pages, Max: m.Limits.Max, HasMax: m.Limits.HasMax}, d.Memory.Limits) {
			return &LinkError{im.Module, im.Name, "incompatible import type"}
		}
		in.Memory = m
	} else {
		m, err := NewMemory(d.Memory.Limits)
		if err != nil {
			return err
		}
		in.Memory = m
	}
	m := in.Memory
	m.owners = append(m.owners, in.Ctx)
	in.Ctx.MemBase = m.Base()
	in.Ctx.MemSize = uintptr(uint64(m.Pages) * pageSize)
	return nil
}

func (in *Instance) linkGlobals(d *ModuleDesc, imports Imports) error {
	if len(d.Globals) == 0 {
		return nil
	}
	if len(d.Globals) <= MaxInlineGlobals {
		in.globals = in.Ctx.InlineGlobals[:2*len(d.Globals)]
	} else {
		in.globals = make([]uint64, 2*len(d.Globals))
	}
	in.importedCells = make([]*uint64, len(d.Globals))
	in.Ctx.Globals = uintptr(unsafe.Pointer(&in.globals[0]))
	for i := range d.Globals {
		g := &d.Globals[i]
		if g.Import != nil {
			imported, ok := imports.Global(g.Import.Module, g.Import.Name)
			if !ok {
				return &LinkError{g.Import.Module, g.Import.Name, "unknown import"}
			}
			if imported.Type != g.Type || imported.Mutable != g.Mutable {
				return &LinkError{g.Import.Module, g.Import.Name, "incompatible import type"}
			}
			in.importedCells[i] = imported.cell
			in.globals[2*i] = uint64(uintptr(unsafe.Pointer(imported.cell)))
			continue
		}
		in.globals[2*i] = in.constValue(&g.Init)
		if g.Type == V128 {
			in.globals[2*i+1] = in.constHi(&g.Init)
		}
	}
	return nil
}

// globalBits reads global i through its import indirection if it has one.
func (in *Instance) globalBits(i uint32) uint64 {
	if imported := in.importedCells[i]; imported != nil {
		return *imported
	}
	return in.globals[2*i]
}

// constHi returns a v128 constant's high word.
func (in *Instance) constHi(k *Const) uint64 {
	if k.Kind == ConstGlobal {
		if imported := in.importedCells[k.Index]; imported != nil {
			return (*[2]uint64)(unsafe.Pointer(imported))[1]
		}
		return in.globals[2*k.Index+1]
	}
	return k.Hi
}

func (in *Instance) constValue(k *Const) uint64 {
	switch k.Kind {
	case ConstGlobal:
		return in.globalBits(k.Index)
	case ConstFunc:
		return uint64(in.FuncRef(k.Index))
	case ConstNull:
		return 0
	}
	return k.Bits
}

func (in *Instance) linkTables(d *ModuleDesc, imports Imports) error {
	if len(d.Tables) == 0 {
		return nil
	}
	in.tables = make([]*Table, len(d.Tables))
	in.cells = make([]TableCell, len(d.Tables))
	in.Ctx.Tables = uintptr(unsafe.Pointer(&in.cells[0]))
	for i := range d.Tables {
		td := &d.Tables[i]
		var t *Table
		if td.Import != nil {
			imported, ok := imports.Table(td.Import.Module, td.Import.Name)
			if !ok {
				return &LinkError{td.Import.Module, td.Import.Name, "unknown import"}
			}
			have := Limits{Min: uint32(len(imported.Entries)), Max: imported.Limits.Max, HasMax: imported.Limits.HasMax}
			if imported.Elem != td.Elem || !limitsMatch(have, td.Limits) {
				return &LinkError{td.Import.Module, td.Import.Name, "incompatible import type"}
			}
			if imported.store != nil && imported.store != in.Store {
				return &LinkError{td.Import.Module, td.Import.Name, "table belongs to another store"}
			}
			t = imported
		} else {
			t = NewTable(td.Elem, td.Limits)
		}
		t.store = in.Store
		in.tables[i] = t
		t.attach(&in.cells[i])
	}
	return nil
}

func (in *Instance) applyData(d *DataDesc) error {
	m := in.Memory
	offset := uint64(uint32(in.constValue(&d.Offset)))
	if m == nil || offset+uint64(len(d.Bytes)) > uint64(m.Pages)*pageSize {
		return &TrapError{Code: TrapMemoryOutOfBounds}
	}
	copy(m.Bytes()[offset:], d.Bytes)
	return nil
}

// callImport dispatches a host-call exit from an import thunk.
func (in *Instance) callImport(index, _, _ uintptr) (uintptr, error) {
	f := &in.imports[index]
	base := len(in.slots)/2 + (len(in.slots) % 2)
	slots := in.slots[base:]
	args := slots[:len(f.Sig.Params)]
	results := slots[:len(f.Sig.Results)]
	return 0, f.Func(args, results)
}

// FindExport returns a module export's index.
func (in *Instance) FindExport(name string, kind ExportKind) (uint32, bool) {
	exports := in.module.desc.Exports
	for i := range exports {
		if exports[i].Name == name && exports[i].Kind == kind {
			return exports[i].Index, true
		}
	}
	return 0, false
}

func (in *Instance) sig(fn uint32) *Sig {
	d := in.module.desc
	return &d.Sigs[d.FuncTypes[fn]]
}

// FuncSig returns function fn's signature.
func (in *Instance) FuncSig(fn uint32) Sig { return *in.sig(fn) }

func mask(t byte, v uint64) uint64 {
	if t == I32 || t == F32 {
		return uint64(uint32(v))
	}
	return v
}

// InvokeIndex calls function fn with raw value bits.
func (in *Instance) InvokeIndex(fn uint32, args []uint64) ([]uint64, error) {
	if int(fn) >= len(in.funcObjs) {
		return nil, fmt.Errorf("rt: no function %d", fn)
	}
	return in.Store.invoke(&in.funcObjs[fn], args)
}

// Invoke calls an exported function by name.
func (in *Instance) Invoke(name string, args []uint64) ([]uint64, error) {
	fn, ok := in.FindExport(name, ExportFunc)
	if !ok {
		return nil, fmt.Errorf("rt: no exported function %q", name)
	}
	return in.InvokeIndex(fn, args)
}

// GlobalBits returns an exported global's bits.
func (in *Instance) GlobalBits(name string) (uint64, bool) {
	i, ok := in.FindExport(name, ExportGlobal)
	if !ok {
		return 0, false
	}
	return mask(in.module.desc.Globals[i].Type, in.globalBits(i)), true
}

// ExportedGlobal returns an exported global as a shareable cell.
func (in *Instance) ExportedGlobal(name string) (*Global, bool) {
	i, ok := in.FindExport(name, ExportGlobal)
	if !ok {
		return nil, false
	}
	g := &in.module.desc.Globals[i]
	cell := in.importedCells[i]
	if cell == nil {
		cell = &in.globals[2*i]
	}
	return &Global{Type: g.Type, Mutable: g.Mutable, cell: cell}, true
}

// ExportedTable returns an exported table.
func (in *Instance) ExportedTable(name string) (*Table, bool) {
	i, ok := in.FindExport(name, ExportTable)
	if !ok {
		return nil, false
	}
	return in.tables[i], true
}

// Table returns table index of the instance's table index space.
func (in *Instance) Table(index uint32) (*Table, bool) {
	if int(index) >= len(in.tables) {
		return nil, false
	}
	return in.tables[index], true
}

// ExportedMemory returns the exported memory.
func (in *Instance) ExportedMemory(name string) (*Memory, bool) {
	if _, ok := in.FindExport(name, ExportMemory); !ok {
		return nil, false
	}
	return in.Memory, true
}

// AdoptMemory makes the instance release its imported memory when its store
// closes, for an importer that created the memory just for this instance.
func (in *Instance) AdoptMemory() { in.ownsImported = true }

func (in *Instance) release() {
	if in.module != nil && in.module.desc.Memory != nil && (in.module.desc.Memory.Import == nil || in.ownsImported) && in.Memory != nil {
		in.Memory.Close()
	}
}
