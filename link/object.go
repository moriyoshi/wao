// Package link combines relocatable Wasm objects and archives, as produced by
// emcc -c and emar, into one fully linked module. It follows wasm-ld's
// behaviour for what Emscripten builds rely on.
package link

import (
	"errors"
	"fmt"
	"sort"

	"github.com/moriyoshi/wao/wasm"
)

// Symbol flags and kinds from the tool conventions' linking section.
const (
	flagWeak      = 0x1
	flagLocal     = 0x2
	flagUndefined = 0x10
	flagExported  = 0x20
	flagExplicit  = 0x40
	flagNoStrip   = 0x80
	flagTLS       = 0x100
	flagAbsolute  = 0x200

	kindFunction byte = 0
	kindData     byte = 1
	kindGlobal   byte = 2
	kindSection  byte = 3
	kindTag      byte = 4
	kindTable    byte = 5

	subSegmentInfo = 5
	subInitFuncs   = 6
	subComdatInfo  = 7
	subSymbolTable = 8

	sectionCustom = 0
	sectionType   = 1
	sectionImport = 2
	sectionFunc   = 3
	sectionTable  = 4
	sectionMemory = 5
	sectionGlobal = 6
	sectionExport = 7
	sectionCode   = 10
	sectionData   = 11
	sectionTag    = 13

	segmentTLS = 0x2

	// maxSegmentAlign is the largest supported alignment, as a power of two.
	maxSegmentAlign = 16

	importFunc   = 0
	importTable  = 1
	importMemory = 2
	importGlobal = 3
)

// Relocation types.
const (
	relocFunctionIndexLEB  = 0
	relocTableIndexSLEB    = 1
	relocTableIndexI32     = 2
	relocMemoryAddrLEB     = 3
	relocMemoryAddrSLEB    = 4
	relocMemoryAddrI32     = 5
	relocTypeIndexLEB      = 6
	relocGlobalIndexLEB    = 7
	relocFunctionOffsetI32 = 8
	relocSectionOffsetI32  = 9
	relocGlobalIndexI32    = 13
	relocTableNumberLEB    = 20
	relocFunctionIndexI32  = 26
)

func relocHasAddend(t byte) bool {
	switch t {
	case relocMemoryAddrLEB, relocMemoryAddrSLEB, relocMemoryAddrI32, relocFunctionOffsetI32, relocSectionOffsetI32,
		11, 14, 15, 16, 17, 21, 22, 23, 25:
		return true
	}
	return false
}

type reloc struct {
	kind   byte
	offset uint32
	index  uint32
	addend int32
}

type objImport struct {
	module, name string
	kind         byte
	typ          uint32 // function imports
}

type function struct {
	file  *object
	typ   uint32
	body  []byte // locals and code, with relocations applied in place
	start uint32 // offset of body in the code section
	end   uint32
	rels  []reloc
	live  bool
	out   uint32
	dead  bool // discarded with its COMDAT group
}

type segment struct {
	file   *object
	name   string
	align  uint32
	flags  uint32
	data   []byte
	start  uint32 // offset of data in the data section
	end    uint32
	rels   []reloc
	live   bool
	dead   bool
	output *outSegment
	offset uint32 // within the output segment
}

type definedGlobal struct {
	typ     wasm.ValType
	mutable bool
	init    int32
	live    bool
	out     uint32
}

type objSymbol struct {
	kind            byte
	flags           uint32
	name            string
	index           uint32 // function, global, table or section index
	segment, offset uint32
	importModule    string
	importName      string
	hasImport       bool
}

func (s *objSymbol) undefined() bool { return s.flags&flagUndefined != 0 }
func (s *objSymbol) weak() bool      { return s.flags&flagWeak != 0 }
func (s *objSymbol) local() bool     { return s.flags&flagLocal != 0 }

type initFunc struct {
	priority uint32
	symbol   uint32
}

type comdat struct {
	name    string
	entries [][2]uint32 // kind, index
}

type object struct {
	name           string
	types          []wasm.FuncType
	imports        []objImport
	importedFuncs  uint32
	importedGlobal uint32
	functions      []*function
	globals        []*definedGlobal
	segments       []*segment
	symbols        []*objSymbol
	initFuncs      []initFunc
	comdats        []comdat
	exportNames    map[uint32]string // function index to export name
	// resolved maps each symbol table entry to its link symbol.
	resolved []*symbol
	typeMap  []uint32
	hasTags  bool
}

// ParseError reports a malformed input.
type ParseError struct {
	File, Message string
}

func (e *ParseError) Error() string { return e.File + ": " + e.Message }

// IsObject reports whether data is a relocatable Wasm object.
func IsObject(data []byte) bool {
	if !wasmMagic(data) {
		return false
	}
	found := false
	eachSection(data, func(id byte, payload []byte, _ int) bool {
		if id == sectionCustom {
			r := &cursor{data: payload}
			if r.name() == "linking" && r.err == nil {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func wasmMagic(data []byte) bool {
	return len(data) >= 8 && string(data[:8]) == "\x00asm\x01\x00\x00\x00"
}

// eachSection walks a module's sections. The walk ends on malformed framing,
// which parseObject reports.
func eachSection(data []byte, visit func(id byte, payload []byte, index int) bool) error {
	r := &cursor{data: data, pos: 8}
	for index := 0; r.pos < len(data); index++ {
		id := r.byte()
		size := r.uleb()
		if r.err != nil || uint64(size) > uint64(len(data)-r.pos) {
			return errors.New("truncated section")
		}
		payload := data[r.pos : r.pos+int(size)]
		r.pos += int(size)
		if !visit(id, payload, index) {
			return nil
		}
	}
	return r.err
}

type cursor struct {
	data []byte
	pos  int
	err  error
}

func (r *cursor) fail() {
	if r.err == nil {
		r.err = errors.New("unexpected end of section")
	}
}

func (r *cursor) byte() byte {
	if r.pos >= len(r.data) {
		r.fail()
		return 0
	}
	b := r.data[r.pos]
	r.pos++
	return b
}

func (r *cursor) uleb() uint32 {
	var v uint64
	for shift := uint(0); shift < 35; shift += 7 {
		b := r.byte()
		v |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return uint32(v)
		}
	}
	r.fail()
	return 0
}

func (r *cursor) sleb() int32 {
	var v int64
	shift := uint(0)
	for shift < 35 {
		b := r.byte()
		v |= int64(b&0x7f) << shift
		shift += 7
		if b&0x80 == 0 {
			if b&0x40 != 0 && shift < 64 {
				v |= -1 << shift
			}
			return int32(v)
		}
	}
	r.fail()
	return 0
}

func (r *cursor) bytes(n uint32) []byte {
	if uint64(n) > uint64(len(r.data)-r.pos) {
		r.fail()
		return nil
	}
	b := r.data[r.pos : r.pos+int(n)]
	r.pos += int(n)
	return b
}

func (r *cursor) name() string { return string(r.bytes(r.uleb())) }

func (r *cursor) limits() {
	if r.byte()&1 != 0 {
		r.uleb()
	}
	r.uleb()
}

func (r *cursor) valTypes() []wasm.ValType {
	n := r.uleb()
	if uint64(n) > uint64(len(r.data)) {
		r.fail()
		return nil
	}
	types := make([]wasm.ValType, n)
	for i := range types {
		types[i] = wasm.ValType(r.byte())
	}
	return types
}

// parseObject reads a relocatable object.
func parseObject(name string, data []byte) (*object, error) {
	o := &object{name: name, exportNames: map[uint32]string{}}
	fail := func(format string, args ...any) error {
		return &ParseError{name, fmt.Sprintf(format, args...)}
	}
	if !wasmMagic(data) {
		return nil, fail("not a Wasm object")
	}
	sections := map[int]byte{}
	var linking []byte
	type relocSection struct {
		target  uint32
		entries []reloc
	}
	var relocSections []relocSection
	var funcTypes []uint32
	var parseErr error
	walkErr := eachSection(data, func(id byte, payload []byte, index int) bool {
		sections[index] = id
		r := &cursor{data: payload}
		switch id {
		case sectionCustom:
			custom := r.name()
			rest := payload[r.pos:]
			if custom == "linking" {
				linking = rest
			} else if len(custom) > 6 && custom[:6] == "reloc." {
				rr := &cursor{data: rest}
				section := relocSection{target: rr.uleb()}
				count := rr.uleb()
				for i := uint32(0); i < count && rr.err == nil; i++ {
					e := reloc{kind: rr.byte(), offset: rr.uleb(), index: rr.uleb()}
					if relocHasAddend(e.kind) {
						e.addend = rr.sleb()
					}
					section.entries = append(section.entries, e)
				}
				if rr.err != nil {
					parseErr = fail("%s: %v", custom, rr.err)
					return false
				}
				relocSections = append(relocSections, section)
			}
			return true
		case sectionType:
			for n := r.uleb(); n > 0 && r.err == nil; n-- {
				if r.byte() != 0x60 {
					parseErr = fail("unsupported type form")
					return false
				}
				params := r.valTypes()
				o.types = append(o.types, wasm.FuncType{Params: params, Results: r.valTypes()})
			}
		case sectionImport:
			for n := r.uleb(); n > 0 && r.err == nil; n-- {
				im := objImport{module: r.name(), name: r.name(), kind: r.byte()}
				switch im.kind {
				case importFunc:
					im.typ = r.uleb()
					o.importedFuncs++
				case importTable:
					r.byte()
					r.limits()
				case importMemory:
					r.limits()
				case importGlobal:
					r.byte()
					r.byte()
					o.importedGlobal++
				default:
					parseErr = fail("unsupported import kind %d", im.kind)
					return false
				}
				o.imports = append(o.imports, im)
			}
		case sectionFunc:
			for n := r.uleb(); n > 0 && r.err == nil; n-- {
				funcTypes = append(funcTypes, r.uleb())
			}
		case sectionGlobal:
			for n := r.uleb(); n > 0 && r.err == nil; n-- {
				g := &definedGlobal{typ: wasm.ValType(r.byte()), mutable: r.byte() != 0}
				if op := r.byte(); op != 0x41 {
					parseErr = fail("unsupported global initializer")
					return false
				}
				g.init = r.sleb()
				r.byte()
				o.globals = append(o.globals, g)
			}
		case sectionExport:
			for n := r.uleb(); n > 0 && r.err == nil; n-- {
				exportName, kind, index := r.name(), r.byte(), r.uleb()
				if kind == 0 {
					o.exportNames[index] = exportName
				}
			}
		case sectionCode:
			n := r.uleb()
			if int(n) != len(funcTypes) {
				parseErr = fail("code and function sections disagree")
				return false
			}
			for i := uint32(0); i < n && r.err == nil; i++ {
				size := r.uleb()
				start := uint32(r.pos)
				body := r.bytes(size)
				o.functions = append(o.functions, &function{file: o, typ: funcTypes[i], body: append([]byte(nil), body...), start: start, end: start + size})
			}
		case sectionData:
			for n := r.uleb(); n > 0 && r.err == nil; n-- {
				switch flags := r.uleb(); flags {
				case 0:
					if op := r.byte(); op != 0x41 {
						parseErr = fail("unsupported data segment offset")
						return false
					}
					r.sleb()
					r.byte()
				case 1:
				default:
					parseErr = fail("unsupported data segment form %d", flags)
					return false
				}
				size := r.uleb()
				start := uint32(r.pos)
				body := r.bytes(size)
				o.segments = append(o.segments, &segment{file: o, data: append([]byte(nil), body...), start: start, end: start + size})
			}
		case sectionTag:
			o.hasTags = true
		}
		if r.err != nil {
			parseErr = fail("section %d: %v", id, r.err)
			return false
		}
		return true
	})
	if parseErr != nil {
		return nil, parseErr
	}
	if walkErr != nil {
		return nil, fail("%v", walkErr)
	}
	if linking == nil {
		return nil, fail("not a relocatable object: it has no linking section")
	}
	if err := o.parseLinking(linking); err != nil {
		return nil, fail("linking section: %v", err)
	}
	if err := o.check(); err != nil {
		return nil, fail("%v", err)
	}
	for i := range relocSections {
		if err := o.checkRelocs(relocSections[i].entries); err != nil && isLinked(sections[int(relocSections[i].target)]) {
			return nil, fail("%v", err)
		}
	}
	for i := range relocSections {
		s := &relocSections[i]
		switch sections[int(s.target)] {
		case sectionCode:
			if err := o.attachCodeRelocs(s.entries); err != nil {
				return nil, fail("%v", err)
			}
		case sectionData:
			if err := o.attachDataRelocs(s.entries); err != nil {
				return nil, fail("%v", err)
			}
		}
		// Relocations against custom sections belong to debug information,
		// which is not kept.
	}
	return o, nil
}

// check validates the indices later stages use without further checks.
func (o *object) check() error {
	for i := range o.imports {
		if o.imports[i].kind == importFunc && int(o.imports[i].typ) >= len(o.types) {
			return errors.New("import has an invalid type")
		}
	}
	for _, f := range o.functions {
		if int(f.typ) >= len(o.types) {
			return errors.New("function has an invalid type")
		}
	}
	for _, seg := range o.segments {
		if seg.align > maxSegmentAlign {
			return fmt.Errorf("data segment %s has an unsupported alignment", seg.name)
		}
	}
	functions := o.importedFuncs + uint32(len(o.functions))
	for _, s := range o.symbols {
		switch s.kind {
		case kindFunction:
			if s.index >= functions {
				return fmt.Errorf("symbol %s has an invalid function index", s.name)
			}
			if !s.undefined() && s.index < o.importedFuncs {
				return fmt.Errorf("defined symbol %s names an import", s.name)
			}
		case kindData:
			if !s.undefined() && int(s.segment) >= len(o.segments) {
				return fmt.Errorf("symbol %s has an invalid segment", s.name)
			}
		case kindGlobal:
			if !s.undefined() && (s.index < o.importedGlobal || int(s.index-o.importedGlobal) >= len(o.globals)) {
				return fmt.Errorf("symbol %s has an invalid global index", s.name)
			}
		}
	}
	for _, f := range o.initFuncs {
		if int(f.symbol) >= len(o.symbols) || o.symbols[f.symbol].kind != kindFunction {
			return errors.New("init function has an invalid symbol")
		}
	}
	for _, c := range o.comdats {
		for _, e := range c.entries {
			switch {
			case e[0] == 0 && int(e[1]) >= len(o.segments), e[0] == 1 && e[1] >= functions:
				return errors.New("comdat entry has an invalid index")
			}
		}
	}
	return nil
}

func isLinked(section byte) bool { return section == sectionCode || section == sectionData }

// relocTargets gives the symbol kind each relocation type refers to.
var relocTargets = map[byte]byte{
	relocFunctionIndexLEB: kindFunction,
	relocFunctionIndexI32: kindFunction,
	relocTableIndexSLEB:   kindFunction,
	relocTableIndexI32:    kindFunction,
	relocMemoryAddrLEB:    kindData,
	relocMemoryAddrSLEB:   kindData,
	relocMemoryAddrI32:    kindData,
	relocGlobalIndexLEB:   kindGlobal,
	relocGlobalIndexI32:   kindGlobal,
	relocTableNumberLEB:   kindTable,
}

func (o *object) checkRelocs(entries []reloc) error {
	for i := range entries {
		e := &entries[i]
		if e.kind == relocTypeIndexLEB {
			if int(e.index) >= len(o.types) {
				return errors.New("relocation names an invalid type")
			}
			continue
		}
		want, known := relocTargets[e.kind]
		if !known {
			return fmt.Errorf("unsupported relocation type %d; position-independent and 64-bit objects are not supported", e.kind)
		}
		if int(e.index) >= len(o.symbols) || o.symbols[e.index].kind != want {
			return errors.New("relocation names an invalid symbol")
		}
	}
	return nil
}

func sortRelocs(entries []reloc) {
	sort.Slice(entries, func(i, j int) bool { return entries[i].offset < entries[j].offset })
}

func (o *object) attachCodeRelocs(entries []reloc) error {
	sortRelocs(entries)
	i := 0
	for _, e := range entries {
		for i < len(o.functions) && e.offset >= o.functions[i].end {
			i++
		}
		if i == len(o.functions) || e.offset < o.functions[i].start {
			return fmt.Errorf("relocation outside any function, at %d", e.offset)
		}
		o.functions[i].rels = append(o.functions[i].rels, e)
	}
	return nil
}

func (o *object) attachDataRelocs(entries []reloc) error {
	sortRelocs(entries)
	i := 0
	for _, e := range entries {
		for i < len(o.segments) && e.offset >= o.segments[i].end {
			i++
		}
		if i == len(o.segments) || e.offset < o.segments[i].start {
			return fmt.Errorf("relocation outside any data segment, at %d", e.offset)
		}
		o.segments[i].rels = append(o.segments[i].rels, e)
	}
	return nil
}

func (o *object) parseLinking(data []byte) error {
	r := &cursor{data: data}
	if v := r.uleb(); v != 2 {
		return fmt.Errorf("unsupported version %d", v)
	}
	for r.pos < len(r.data) && r.err == nil {
		kind := r.byte()
		size := r.uleb()
		sub := &cursor{data: r.bytes(size)}
		if r.err != nil {
			break
		}
		switch kind {
		case subSegmentInfo:
			count := sub.uleb()
			if int(count) != len(o.segments) {
				return errors.New("segment info does not match the data section")
			}
			for i := uint32(0); i < count && sub.err == nil; i++ {
				s := o.segments[i]
				s.name, s.align, s.flags = sub.name(), sub.uleb(), sub.uleb()
			}
		case subInitFuncs:
			for n := sub.uleb(); n > 0 && sub.err == nil; n-- {
				o.initFuncs = append(o.initFuncs, initFunc{priority: sub.uleb(), symbol: sub.uleb()})
			}
		case subComdatInfo:
			for n := sub.uleb(); n > 0 && sub.err == nil; n-- {
				c := comdat{name: sub.name()}
				sub.uleb() // flags
				for k := sub.uleb(); k > 0 && sub.err == nil; k-- {
					c.entries = append(c.entries, [2]uint32{uint32(sub.byte()), sub.uleb()})
				}
				o.comdats = append(o.comdats, c)
			}
		case subSymbolTable:
			if err := o.parseSymbols(sub); err != nil {
				return err
			}
		}
		if sub.err != nil {
			return sub.err
		}
	}
	return r.err
}

// importOf returns the nth import of the given kind.
func (o *object) importOf(kind byte, index uint32) *objImport {
	for i := range o.imports {
		if o.imports[i].kind != kind {
			continue
		}
		if index == 0 {
			return &o.imports[i]
		}
		index--
	}
	return nil
}

func (o *object) parseSymbols(r *cursor) error {
	for n := r.uleb(); n > 0 && r.err == nil; n-- {
		s := &objSymbol{kind: r.byte(), flags: r.uleb()}
		switch s.kind {
		case kindFunction, kindGlobal, kindTable, kindTag:
			s.index = r.uleb()
			if !s.undefined() || s.flags&flagExplicit != 0 {
				s.name = r.name()
			}
			if s.undefined() {
				kind := map[byte]byte{kindFunction: importFunc, kindGlobal: importGlobal, kindTable: importTable}[s.kind]
				if s.kind != kindTag {
					im := o.importOf(kind, s.index)
					if im == nil {
						return fmt.Errorf("symbol refers to missing import %d", s.index)
					}
					if s.name == "" {
						s.name = im.name
					}
					s.importModule, s.importName, s.hasImport = im.module, im.name, true
				}
			}
		case kindData:
			s.name = r.name()
			if !s.undefined() {
				s.segment, s.offset = r.uleb(), r.uleb()
				r.uleb() // size
			}
		case kindSection:
			s.index = r.uleb()
		default:
			return fmt.Errorf("unsupported symbol kind %d", s.kind)
		}
		o.symbols = append(o.symbols, s)
	}
	return r.err
}

// signature returns a defined or imported function's type.
func (o *object) signature(index uint32) *wasm.FuncType {
	if index < o.importedFuncs {
		return &o.types[o.importOf(importFunc, index).typ]
	}
	return &o.types[o.functions[index-o.importedFuncs].typ]
}
