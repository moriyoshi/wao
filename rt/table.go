package rt

import (
	"errors"
	"fmt"
	"unsafe"
)

// maxTableEntries bounds a table's growth; table.grow fails beyond it.
const maxTableEntries = 1 << 24

// Table is a table of references. Instances sharing it see its growth.
type Table struct {
	Elem   byte
	Limits Limits
	// Entries is the table's contents. Growth replaces the slice.
	Entries []TableEntry

	store *Store
	// cells are the instance views to update when the table grows.
	cells []*TableCell
}

// NewTable returns a table of null elements.
func NewTable(elem byte, limits Limits) *Table {
	return &Table{Elem: elem, Limits: limits, Entries: make([]TableEntry, limits.Min)}
}

func (t *Table) attach(c *TableCell) {
	t.cells = append(t.cells, c)
	t.publish(c)
}

func (t *Table) publish(c *TableCell) {
	*c = TableCell{}
	if len(t.Entries) != 0 {
		*c = TableCell{Base: uintptr(unsafe.Pointer(&t.Entries[0])), Len: uintptr(len(t.Entries))}
	}
}

// Len returns the number of elements.
func (t *Table) Len() uint32 { return uint32(len(t.Entries)) }

var errTableStore = errors.New("rt: the table is not linked to a store")

// ErrBadRef reports a funcref that does not point to a function object of the
// store it is used in.
var ErrBadRef = errors.New("rt: not a function reference of this store")

// entry checks a reference supplied by the host and returns the element that
// holds it.
func (t *Table) entry(ref uint64) (TableEntry, error) {
	if ref == 0 {
		return TableEntry{}, nil
	}
	if t.Elem != FuncRef {
		return TableEntry{Ref: uintptr(ref)}, nil
	}
	if t.store == nil {
		return TableEntry{}, errTableStore
	}
	o := t.store.funcObject(ref)
	if o == nil {
		return TableEntry{}, ErrBadRef
	}
	return *o, nil
}

// trusted returns the element for a reference that came from guest code or
// from a checked host value, so it is null or a live object. The object is
// found by address rather than by converting the word to a pointer, which Go
// does not allow for its own allocations.
func (t *Table) trusted(ref uint64) TableEntry {
	if ref == 0 {
		return TableEntry{}
	}
	if t.Elem != FuncRef {
		return TableEntry{Ref: uintptr(ref)}
	}
	if o := t.store.funcObject(ref); o != nil {
		return *o
	}
	panic("rt: a guest reference does not point to a function object")
}

func tableTrap() error { return &TrapError{Code: TrapTableOutOfBounds} }

// Get returns element i's reference.
func (t *Table) Get(i uint32) (uint64, error) {
	if i >= t.Len() {
		return 0, tableTrap()
	}
	return uint64(t.Entries[i].Ref), nil
}

// Set stores a reference in element i. A funcref must come from the store
// the table is linked to.
func (t *Table) Set(i uint32, ref uint64) error {
	e, err := t.entry(ref)
	if err != nil {
		return err
	}
	if i >= t.Len() {
		return tableTrap()
	}
	t.Entries[i] = e
	return nil
}

// Grow adds delta elements holding ref and returns the old length, or -1 if
// the table cannot grow that far.
func (t *Table) Grow(delta uint32, ref uint64) (int32, error) {
	e, err := t.entry(ref)
	if err != nil {
		return -1, err
	}
	return t.grow(delta, e), nil
}

func (t *Table) grow(delta uint32, e TableEntry) int32 {
	old := uint64(len(t.Entries))
	next := old + uint64(delta)
	bound := uint64(maxTableEntries)
	if t.Limits.HasMax && uint64(t.Limits.Max) < bound {
		bound = uint64(t.Limits.Max)
	}
	if next > bound {
		return -1
	}
	if delta != 0 {
		entries := make([]TableEntry, next)
		copy(entries, t.Entries)
		for i := old; i < next; i++ {
			entries[i] = e
		}
		t.Entries = entries
		for _, c := range t.cells {
			t.publish(c)
		}
	}
	return int32(old)
}

func (t *Table) fill(i, n uint32, e TableEntry) error {
	if uint64(i)+uint64(n) > uint64(t.Len()) {
		return tableTrap()
	}
	for j := range t.Entries[i : i+n] {
		t.Entries[i+uint32(j)] = e
	}
	return nil
}

// init copies trusted references into the table, as table.init does.
func (t *Table) init(offset uint32, refs []uint64) error {
	if uint64(offset)+uint64(len(refs)) > uint64(t.Len()) {
		return tableTrap()
	}
	for j, ref := range refs {
		t.Entries[offset+uint32(j)] = t.trusted(ref)
	}
	return nil
}

// Call calls the function in element index, which must have signature sig,
// as call_indirect does.
func (t *Table) Call(index uint32, sig Sig, args []uint64) ([]uint64, error) {
	if t.Elem != FuncRef || t.store == nil {
		return nil, errTableStore
	}
	if index >= t.Len() {
		return nil, &TrapError{Code: TrapUndefinedElement}
	}
	e := t.Entries[index]
	if e.Code == 0 {
		return nil, &TrapError{Code: TrapUninitializedElement}
	}
	if e.Sig != canonicalSig(&sig) {
		return nil, &TrapError{Code: TrapSignatureMismatch}
	}
	return t.store.invoke(&e, args)
}

// FuncRef returns the reference to function fn of the instance.
func (in *Instance) FuncRef(fn uint32) uint64 {
	return uint64(uintptr(unsafe.Pointer(&in.funcObjs[fn])))
}

// funcObject returns the function object ref points to, or nil if it points
// to none of the store's.
func (s *Store) funcObject(ref uint64) *TableEntry {
	if o := objectIn(s.lastObjs, ref); o != nil {
		return o
	}
	for _, in := range s.instances {
		if o := objectIn(in.funcObjs, ref); o != nil {
			s.lastObjs = in.funcObjs
			return o
		}
	}
	return nil
}

func objectIn(objs []TableEntry, ref uint64) *TableEntry {
	n := len(objs)
	if n == 0 {
		return nil
	}
	base := uint64(uintptr(unsafe.Pointer(&objs[0])))
	if ref >= base && ref-base < uint64(n)*uint64(SizeTableEntry) && (ref-base)%uint64(SizeTableEntry) == 0 {
		return &objs[(ref-base)/uint64(SizeTableEntry)]
	}
	return nil
}

// NewFunc returns a reference to a Go function that guest code can call once
// it is placed in a table. fn follows the FuncImport contract. The reference
// belongs to the store.
func (s *Store) NewFunc(sig Sig, fn func(args, results []uint64) error) uint64 {
	n := max(len(sig.Params), len(sig.Results), regArgs+1)
	in := s.newInstance(nil, n)
	in.imports = []FuncImport{{Sig: sig, Func: fn}}
	in.Host = (*Instance).callFunc
	in.funcObjs = []TableEntry{{Code: hostFuncAddr(), Ctx: uintptr(unsafe.Pointer(in.Ctx)), Sig: canonicalSig(&sig)}}
	o := &in.funcObjs[0]
	o.Ref = uintptr(unsafe.Pointer(o))
	return uint64(o.Ref)
}

// callFunc services the exit of a function made by NewFunc. Its stub left the
// register arguments in the host slots; the rest are in the slots.
func (in *Instance) callFunc(_, _, _ uintptr) (uintptr, error) {
	f := &in.imports[0]
	base := len(in.slots)/2 + (len(in.slots) % 2)
	host := in.slots[base:]
	for i := regArgs; i < len(f.Sig.Params); i++ {
		host[i] = in.slots[i-regArgs]
	}
	args := host[:len(f.Sig.Params)]
	for i, t := range f.Sig.Params {
		args[i] = mask(t, args[i])
	}
	results := host[:len(f.Sig.Results)]
	if err := f.Func(args, results); err != nil {
		return 0, err
	}
	if len(results) == 0 {
		return 0, nil
	}
	for i := 1; i < len(results); i++ {
		in.slots[i-1] = mask(f.Sig.Results[i], results[i])
	}
	return uintptr(mask(f.Sig.Results[0], results[0])), nil
}

// CallRef calls the function a funcref points to.
func (s *Store) CallRef(ref uint64, args []uint64) ([]uint64, error) {
	if ref == 0 {
		return nil, &TrapError{Code: TrapUninitializedElement}
	}
	o := s.funcObject(ref)
	if o == nil {
		return nil, ErrBadRef
	}
	return s.invoke(o, args)
}

// RefSig returns the signature of the function a funcref points to.
func (s *Store) RefSig(ref uint64) (Sig, bool) {
	o := s.funcObject(ref)
	if o == nil {
		return Sig{}, false
	}
	return *sigOfID(o.Sig), true
}

// invoke calls a function object with raw value bits.
func (s *Store) invoke(o *TableEntry, args []uint64) ([]uint64, error) {
	sig := sigOfID(o.Sig)
	callee := s.contexts[o.Ctx].owner
	if len(args) != len(sig.Params) {
		return nil, fmt.Errorf("rt: function takes %d arguments, not %d", len(sig.Params), len(args))
	}
	var regs [7]uintptr
	for i, v := range args {
		t := sig.Params[i]
		if t == FuncRef && v != 0 && s.funcObject(v) == nil {
			return nil, fmt.Errorf("rt: argument %d: %w", i, ErrBadRef)
		}
		if i < regArgs {
			regs[i] = uintptr(mask(t, v))
		} else {
			callee.slots[i-regArgs] = mask(t, v)
		}
	}
	first, err := s.call(callee.Ctx, o.Code, &regs)
	if err != nil {
		return nil, err
	}
	results := make([]uint64, len(sig.Results))
	for i, t := range sig.Results {
		if i == 0 {
			results[i] = mask(t, uint64(first))
		} else {
			results[i] = mask(t, callee.slots[i-1])
		}
	}
	return results, nil
}

// bulkExit services the bulk memory, table and segment exits.
func (in *Instance) bulkExit(code uintptr, a0, a1, a2 uint64) (uintptr, error) {
	kind, x, y := exitImmediates(code)
	switch kind {
	case ExitMemoryInit:
		data := in.data[x]
		d, s, n := uint64(uint32(a0)), uint64(uint32(a1)), uint64(uint32(a2))
		if s+n > uint64(len(data)) || d+n > uint64(in.Memory.Pages)*pageSize {
			return 0, &TrapError{Code: TrapMemoryOutOfBounds}
		}
		copy(in.Memory.region[d:d+n], data[s:s+n])
		return 0, nil
	case ExitDataDrop:
		in.data[x] = nil
		return 0, nil
	case ExitElemDrop:
		in.elems[x] = nil
		return 0, nil
	case ExitTableSet:
		t := in.tables[x]
		i := uint32(a0)
		if i >= t.Len() {
			return 0, tableTrap()
		}
		t.Entries[i] = t.trusted(a1)
		return 0, nil
	case ExitTableGrow:
		t := in.tables[x]
		return uintptr(uint32(t.grow(uint32(a1), t.trusted(a0)))), nil
	case ExitTableFill:
		t := in.tables[x]
		return 0, t.fill(uint32(a0), uint32(a2), t.trusted(a1))
	case ExitTableCopy:
		dst, src := in.tables[x], in.tables[y]
		d, s, n := uint64(uint32(a0)), uint64(uint32(a1)), uint64(uint32(a2))
		if s+n > uint64(src.Len()) || d+n > uint64(dst.Len()) {
			return 0, tableTrap()
		}
		copy(dst.Entries[d:d+n], src.Entries[s:s+n])
		return 0, nil
	case ExitTableInit:
		t, refs := in.tables[x], in.elems[y]
		s, n := uint64(uint32(a1)), uint64(uint32(a2))
		if s+n > uint64(len(refs)) {
			return 0, tableTrap()
		}
		return 0, t.init(uint32(a0), refs[s:s+n])
	}
	panic("rt: bad exit code")
}
