package emscripten

import (
	"errors"
	"fmt"
	"strings"

	"github.com/moriyoshi/wao/rt"
)

// A main module built for dynamic linking (-sMAIN_MODULE with an Emscripten
// that links it as position-independent code) imports where its data, table
// entries and stack go, and the addresses of its own symbols through the
// GOT.mem and GOT.func modules. The glue picks the layout; this file does the
// same: data at the global base, then the stack, then the heap.

// DylinkInfo is what a module's dylink.0 section says.
type DylinkInfo struct {
	MemorySize, MemoryAlign uint32 // bytes; log2 alignment
	TableSize, TableAlign   uint32
	// Needed lists the shared libraries the module loads at startup.
	Needed []string
}

var errDylink = errors.New("emscripten: malformed dylink.0 section")

// ParseDylink decodes a dylink.0 custom section.
func ParseDylink(data []byte) (*DylinkInfo, error) {
	info := &DylinkInfo{}
	p := 0
	uleb := func() uint32 {
		var v uint64
		for shift := 0; shift < 35; shift += 7 {
			if p >= len(data) {
				panic(errDylink)
			}
			b := data[p]
			p++
			v |= uint64(b&0x7f) << shift
			if b&0x80 == 0 {
				if v > 0xffffffff {
					panic(errDylink)
				}
				return uint32(v)
			}
		}
		panic(errDylink)
	}
	err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				if r != errDylink {
					panic(r)
				}
				err = errDylink
			}
		}()
		for p < len(data) {
			kind := data[p]
			p++
			size := uleb()
			if uint64(p)+uint64(size) > uint64(len(data)) {
				return errDylink
			}
			end := p + int(size)
			switch kind {
			case 1: // WASM_DYLINK_MEM_INFO
				info.MemorySize, info.MemoryAlign, info.TableSize, info.TableAlign = uleb(), uleb(), uleb(), uleb()
			case 2: // WASM_DYLINK_NEEDED
				for n := uleb(); n > 0; n-- {
					length := uleb()
					if uint64(p)+uint64(length) > uint64(end) {
						return errDylink
					}
					info.Needed = append(info.Needed, string(data[p:p+int(length)]))
					p += int(length)
				}
			}
			if p > end {
				return errDylink
			}
			p = end
		}
		return nil
	}()
	if err != nil {
		return nil, err
	}
	if info.MemoryAlign > 16 || info.TableAlign > 16 {
		return nil, errDylink
	}
	return info, nil
}

const (
	globalBase = 1024
	// DefaultStackSize is the C stack of a dynamically linked main module,
	// whose stack wao places. Static modules size their own.
	DefaultStackSize = 8 << 20
	// tableBase leaves element 0 null, so a null function pointer traps.
	tableBase = 1
	gotMem    = "GOT.mem"
	gotFunc   = "GOT.func"
)

// dylink is the layout and the cells a dynamically linked module imports.
type dylink struct {
	info                                 *DylinkInfo
	memoryBase, stackLow, stackHigh, end uint32
	globals                              map[string]*rt.Global // env globals by name
	got                                  map[string]*rt.Global // "GOT.mem.x" or "GOT.func.x"
}

func alignUp(v, align uint64) uint64 { return (v + align - 1) &^ (align - 1) }

// newDylink lays out a module that imports __memory_base, or returns nil for
// one that does not need it.
func newDylink(d *rt.ModuleDesc, stackSize uint32) (*dylink, error) {
	pic := false
	for i := range d.Globals {
		if im := d.Globals[i].Import; im != nil && im.Module == moduleEnv && im.Name == "__memory_base" {
			pic = true
		}
	}
	if !pic {
		return nil, nil
	}
	data, ok := d.CustomSection("dylink.0")
	if !ok {
		return nil, errors.New("emscripten: the module imports __memory_base but has no dylink.0 section")
	}
	info, err := ParseDylink(data)
	if err != nil {
		return nil, err
	}
	if len(info.Needed) != 0 {
		return nil, fmt.Errorf("emscripten: the module needs shared libraries (%s), which wao cannot load", strings.Join(info.Needed, ", "))
	}
	if stackSize == 0 {
		stackSize = DefaultStackSize
	}
	base := alignUp(globalBase, 1<<info.MemoryAlign)
	low := alignUp(base+uint64(info.MemorySize), 16)
	high := alignUp(low+uint64(stackSize), 16)
	if high > 1<<32-pageSizeBytes {
		return nil, errors.New("emscripten: the module's data and stack do not fit in memory")
	}
	l := &dylink{
		info: info, memoryBase: uint32(base), stackLow: uint32(low), stackHigh: uint32(high), end: uint32(high),
		globals: map[string]*rt.Global{
			"__memory_base":   rt.NewGlobal(rt.I32, false, base),
			"__table_base":    rt.NewGlobal(rt.I32, false, tableBase),
			"__stack_pointer": rt.NewGlobal(rt.I32, true, high),
		},
		got: map[string]*rt.Global{},
	}
	for i := range d.Globals {
		im := d.Globals[i].Import
		if im == nil || (im.Module != gotMem && im.Module != gotFunc) {
			continue
		}
		l.got[im.Module+"."+im.Name] = rt.NewGlobal(d.Globals[i].Type, d.Globals[i].Mutable, 0)
	}
	return l, nil
}

const pageSizeBytes = 1 << 16

// global serves an imported global.
func (l *dylink) global(module, name string) (*rt.Global, bool) {
	if module == moduleEnv {
		g, ok := l.globals[name]
		return g, ok
	}
	g, ok := l.got[module+"."+name]
	return g, ok
}

// memoryPages returns how many pages the memory needs at instantiation.
func (l *dylink) memoryPages() uint32 {
	return uint32(alignUp(uint64(l.end), pageSizeBytes) / pageSizeBytes)
}

// tableLength returns how many elements the table needs at instantiation.
func (l *dylink) tableLength() uint32 { return tableBase + l.info.TableSize }

// resolve fills the GOT once the module's own exports exist, as the glue's
// reportUndefinedSymbols does: data symbols become addresses, and functions
// get a table element each.
func (l *dylink) resolve(m *Module) error {
	for key, g := range l.got {
		if name, ok := strings.CutPrefix(key, gotFunc+"."); ok {
			fn, ok := m.export(name)
			if !ok {
				return fmt.Errorf("emscripten: undefined function %s", name)
			}
			index, err := m.appendFunction(m.in.FuncRef(fn))
			if err != nil {
				return err
			}
			g.Set(uint64(index))
			continue
		}
		name := strings.TrimPrefix(key, gotMem+".")
		switch name {
		case "__heap_base", "__stack_high":
			g.Set(uint64(l.stackHigh))
			continue
		case "__stack_low":
			g.Set(uint64(l.stackLow))
			continue
		}
		v, ok := m.in.GlobalBits(name)
		if !ok {
			return fmt.Errorf("emscripten: undefined symbol %s", name)
		}
		g.Set(uint64(uint32(v) + l.memoryBase))
	}
	return nil
}
