package rt

import (
	"encoding/binary"
	"errors"
)

const descMagic = "WAOD\x03"

var errBadDesc = errors.New("rt: corrupt module description")

type descWriter struct{ b []byte }

func (w *descWriter) uint(v uint64)  { w.b = binary.AppendUvarint(w.b, v) }
func (w *descWriter) bytes(b []byte) { w.uint(uint64(len(b))); w.b = append(w.b, b...) }
func (w *descWriter) str(s string)   { w.bytes([]byte(s)) }
func (w *descWriter) flag(v bool) {
	if v {
		w.uint(1)
	} else {
		w.uint(0)
	}
}

func (w *descWriter) limits(l Limits) {
	w.uint(uint64(l.Min))
	w.uint(uint64(l.Max))
	w.flag(l.HasMax)
}

func (w *descWriter) constant(k Const) {
	w.uint(uint64(k.Kind))
	w.uint(k.Bits)
	w.uint(k.Hi)
	w.uint(uint64(k.Index))
}

func (w *descWriter) importDesc(im *ImportDesc) {
	w.flag(im != nil)
	if im != nil {
		w.str(im.Module)
		w.str(im.Name)
		w.uint(uint64(im.Sig))
	}
}

func (w *descWriter) uints(list []uint32) {
	w.uint(uint64(len(list)))
	for _, v := range list {
		w.uint(uint64(v))
	}
}

// Marshal encodes the description for embedding in a native object.
func (d *ModuleDesc) Marshal() []byte {
	w := &descWriter{b: []byte(descMagic)}
	w.uint(uint64(len(d.Sigs)))
	for i := range d.Sigs {
		w.bytes(d.Sigs[i].Params)
		w.bytes(d.Sigs[i].Results)
	}
	w.uints(d.FuncOffsets)
	w.uints(d.FuncTypes)
	w.uint(uint64(len(d.Imports)))
	for i := range d.Imports {
		w.importDesc(&d.Imports[i])
	}
	w.flag(d.Memory != nil)
	if d.Memory != nil {
		w.importDesc(d.Memory.Import)
		w.limits(d.Memory.Limits)
	}
	w.uint(uint64(len(d.Tables)))
	for i := range d.Tables {
		t := &d.Tables[i]
		w.importDesc(t.Import)
		w.uint(uint64(t.Elem))
		w.limits(t.Limits)
	}
	w.uint(uint64(len(d.Globals)))
	for i := range d.Globals {
		g := &d.Globals[i]
		w.importDesc(g.Import)
		w.uint(uint64(g.Type))
		w.flag(g.Mutable)
		w.constant(g.Init)
	}
	w.uint(uint64(len(d.Elems)))
	for i := range d.Elems {
		e := &d.Elems[i]
		w.uint(uint64(e.Mode))
		w.uint(uint64(e.Type))
		w.uint(uint64(e.Table))
		w.constant(e.Offset)
		w.uint(uint64(len(e.Init)))
		for j := range e.Init {
			w.constant(e.Init[j])
		}
	}
	w.uint(uint64(len(d.Data)))
	for i := range d.Data {
		w.uint(uint64(d.Data[i].Mode))
		w.constant(d.Data[i].Offset)
		w.bytes(d.Data[i].Bytes)
	}
	w.uint(uint64(len(d.Exports)))
	for i := range d.Exports {
		e := &d.Exports[i]
		w.str(e.Name)
		w.uint(uint64(e.Kind))
		w.uint(uint64(e.Index))
	}
	w.uint(uint64(d.Start + 1))
	w.uint(uint64(d.Slots))
	w.uint(uint64(d.RegArgs))
	w.bytes(d.BrTables)
	w.uint(uint64(len(d.Custom)))
	for i := range d.Custom {
		w.str(d.Custom[i].Name)
		w.bytes(d.Custom[i].Data)
	}
	return w.b
}

type descReader struct {
	b   []byte
	bad bool
}

func (r *descReader) uint() uint64 {
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.fail()
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *descReader) fail() {
	r.bad = true
	r.b = nil
}

// count reads a list length, which cannot exceed the bytes that remain.
func (r *descReader) count() int {
	n := r.uint()
	if n > uint64(len(r.b)) {
		r.fail()
		return 0
	}
	return int(n)
}

// bytes returns a view of the description, so segments are not copied.
func (r *descReader) bytes() []byte {
	n := r.count()
	s := r.b[:n:n]
	r.b = r.b[n:]
	return s
}

func (r *descReader) str() string { return string(r.bytes()) }

func (r *descReader) u32() uint32 { return uint32(r.uint()) }

func (r *descReader) flag() bool { return r.uint() != 0 }

func (r *descReader) limits() Limits {
	return Limits{Min: r.u32(), Max: r.u32(), HasMax: r.flag()}
}

func (r *descReader) constant() Const {
	return Const{Kind: ConstKind(r.uint()), Bits: r.uint(), Hi: r.uint(), Index: r.u32()}
}

func (r *descReader) importDesc() *ImportDesc {
	if !r.flag() {
		return nil
	}
	return &ImportDesc{Module: r.str(), Name: r.str(), Sig: r.u32()}
}

func (r *descReader) uints() []uint32 {
	list := make([]uint32, r.count())
	for i := range list {
		list[i] = r.u32()
	}
	return list
}

// UnmarshalDesc decodes a description. The result refers to b.
func UnmarshalDesc(b []byte) (*ModuleDesc, error) {
	if len(b) < len(descMagic) || string(b[:len(descMagic)]) != descMagic {
		return nil, errBadDesc
	}
	r := &descReader{b: b[len(descMagic):]}
	d := &ModuleDesc{}
	d.Sigs = make([]Sig, r.count())
	for i := range d.Sigs {
		d.Sigs[i] = Sig{Params: r.bytes(), Results: r.bytes()}
	}
	d.FuncOffsets = r.uints()
	d.FuncTypes = r.uints()
	d.Imports = make([]ImportDesc, r.count())
	for i := range d.Imports {
		if im := r.importDesc(); im != nil {
			d.Imports[i] = *im
		}
	}
	if r.flag() {
		d.Memory = &MemoryDesc{Import: r.importDesc(), Limits: r.limits()}
	}
	d.Tables = make([]TableDesc, r.count())
	for i := range d.Tables {
		d.Tables[i] = TableDesc{Import: r.importDesc(), Elem: byte(r.uint()), Limits: r.limits()}
	}
	d.Globals = make([]GlobalDesc, r.count())
	for i := range d.Globals {
		d.Globals[i] = GlobalDesc{Import: r.importDesc(), Type: byte(r.uint()), Mutable: r.flag(), Init: r.constant()}
	}
	d.Elems = make([]ElemDesc, r.count())
	for i := range d.Elems {
		e := &d.Elems[i]
		e.Mode = SegmentMode(r.uint())
		e.Type = byte(r.uint())
		e.Table = r.u32()
		e.Offset = r.constant()
		e.Init = make([]Const, r.count())
		for j := range e.Init {
			e.Init[j] = r.constant()
		}
	}
	d.Data = make([]DataDesc, r.count())
	for i := range d.Data {
		d.Data[i] = DataDesc{Mode: SegmentMode(r.uint()), Offset: r.constant(), Bytes: r.bytes()}
	}
	d.Exports = make([]ExportDesc, r.count())
	for i := range d.Exports {
		d.Exports[i] = ExportDesc{Name: r.str(), Kind: ExportKind(r.uint()), Index: r.u32()}
	}
	d.Start = int(r.uint()) - 1
	d.Slots = int(r.uint())
	d.RegArgs = int(r.uint())
	d.BrTables = r.bytes()
	if n := r.count(); n != 0 {
		d.Custom = make([]CustomDesc, n)
		for i := range d.Custom {
			d.Custom[i] = CustomDesc{Name: r.str(), Data: r.bytes()}
		}
	}
	if r.bad {
		return nil, errBadDesc
	}
	return d, nil
}
