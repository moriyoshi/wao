package rt

import (
	"reflect"
	"testing"
)

func TestDescRoundTrip(t *testing.T) {
	limit := Limits{Min: 1, Max: 9, HasMax: true}
	want := &ModuleDesc{
		Sigs:        []Sig{{Params: []byte{I32, I64}, Results: []byte{F64}}, {Params: []byte{}, Results: []byte{}}},
		FuncOffsets: []uint32{16, 64, 1 << 30},
		FuncTypes:   []uint32{0, 1, 0},
		Imports:     []ImportDesc{{Module: "env", Name: "f", Sig: 1}},
		Memory:      &MemoryDesc{Import: &ImportDesc{Module: "env", Name: "memory"}, Limits: limit},
		Tables:      []TableDesc{{Elem: 0x70, Limits: Limits{Min: 4}}, {Import: &ImportDesc{Module: "a", Name: "t"}, Elem: 0x6f}},
		Globals: []GlobalDesc{
			{Import: &ImportDesc{Module: "g", Name: "x"}, Type: I32},
			{Type: F64, Mutable: true, Init: Const{Bits: 1 << 63}},
			{Type: I32, Init: Const{Kind: ConstGlobal, Index: 0}},
		},
		Elems: []ElemDesc{
			{Type: FuncRef, Table: 1, Offset: Const{Kind: ConstGlobal}, Init: []Const{{Kind: ConstFunc, Index: 2}, {Kind: ConstNull}}},
			{Mode: SegmentPassive, Type: ExternRef, Init: []Const{{Kind: ConstNull}}},
		},
		Data:     []DataDesc{{Offset: Const{Bits: 8}, Bytes: []byte("hello")}, {Mode: SegmentPassive, Bytes: []byte("x")}},
		Exports:  []ExportDesc{{Name: "memory", Kind: ExportMemory}, {Name: "run", Kind: ExportFunc, Index: 2}},
		Start:    -1,
		Slots:    3,
		RegArgs:  7,
		BrTables: []byte{1, 0, 0, 0},
		Custom:   []CustomDesc{{Name: "dylink.0", Data: []byte{1, 2}}},
	}
	got, err := UnmarshalDesc(want.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, want)
	}
}

func TestDescRejectsCorruption(t *testing.T) {
	data := (&ModuleDesc{Start: 2, Slots: 1, Exports: []ExportDesc{{Name: "x"}}}).Marshal()
	for n := 0; n < len(data); n++ {
		if _, err := UnmarshalDesc(data[:n]); err == nil {
			t.Fatalf("truncation to %d bytes was accepted", n)
		}
	}
}
