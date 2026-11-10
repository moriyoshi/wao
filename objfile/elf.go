// Package objfile writes the native objects that wao hands to the Go linker.
package objfile

import (
	"debug/elf"
	"encoding/binary"
)

// Object is a relocation-free relocatable object with one global symbol. Go
// assembly may only call that symbol: the linker rejects address loads of host
// symbols under external linking, so Text starts with a stub returning its own
// address. Read-only data lives in Text too, reached relative to that address.
type Object struct {
	Machine    elf.Machine
	Text       []byte
	TextSymbol string
}

const (
	ehdrSize = 64
	shdrSize = 64
	symSize  = 24
)

type section struct {
	name    string
	kind    elf.SectionType
	flags   elf.SectionFlag
	data    []byte
	link    uint32
	info    uint32
	align   uint64
	entsize uint64
}

// Bytes encodes the object as a little-endian ELF64 ET_REL file.
func (o *Object) Bytes() []byte {
	le := binary.LittleEndian
	strtab := []byte{0}
	addName := func(name string) uint32 {
		at := uint32(len(strtab))
		strtab = append(append(strtab, name...), 0)
		return at
	}
	symtab := make([]byte, symSize, symSize*2)
	addSymbol := func(name string, kind elf.SymType, shndx uint16, size int) {
		var s [symSize]byte
		le.PutUint32(s[0:], addName(name))
		s[4] = byte(elf.STB_GLOBAL)<<4 | byte(kind)
		le.PutUint16(s[6:], shndx)
		le.PutUint64(s[16:], uint64(size))
		symtab = append(symtab, s[:]...)
	}
	addSymbol(o.TextSymbol, elf.STT_FUNC, 1, len(o.Text))

	sections := []section{
		// 64 matches lower's function alignment, which only holds if the
		// linker places the section on it.
		{name: ".text", kind: elf.SHT_PROGBITS, flags: elf.SHF_ALLOC | elf.SHF_EXECINSTR, data: o.Text, align: 64},
		{name: ".note.GNU-stack", kind: elf.SHT_PROGBITS, align: 1},
		// Every symbol is global, so the first global follows the null entry.
		{name: ".symtab", kind: elf.SHT_SYMTAB, data: symtab, link: 4, info: 1, align: 8, entsize: symSize},
		{name: ".strtab", kind: elf.SHT_STRTAB, data: strtab, align: 1},
		{name: ".shstrtab", kind: elf.SHT_STRTAB, align: 1},
	}
	shstrtab := []byte{0}
	names := make([]uint32, len(sections))
	for i := range sections {
		names[i] = uint32(len(shstrtab))
		shstrtab = append(append(shstrtab, sections[i].name...), 0)
	}
	sections[len(sections)-1].data = shstrtab

	out := make([]byte, ehdrSize)
	headers := make([]byte, shdrSize*(len(sections)+1))
	for i, s := range sections {
		if s.align > 1 {
			out = append(out, make([]byte, -len(out)&int(s.align-1))...)
		}
		h := headers[shdrSize*(i+1):]
		le.PutUint32(h[0:], names[i])
		le.PutUint32(h[4:], uint32(s.kind))
		le.PutUint64(h[8:], uint64(s.flags))
		le.PutUint64(h[24:], uint64(len(out)))
		le.PutUint64(h[32:], uint64(len(s.data)))
		le.PutUint32(h[40:], s.link)
		le.PutUint32(h[44:], s.info)
		le.PutUint64(h[48:], s.align)
		le.PutUint64(h[56:], s.entsize)
		out = append(out, s.data...)
	}
	out = append(out, make([]byte, -len(out)&7)...)
	shoff := len(out)
	out = append(out, headers...)

	copy(out, "\x7fELF")
	out[4], out[5], out[6] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)
	le.PutUint16(out[16:], uint16(elf.ET_REL))
	le.PutUint16(out[18:], uint16(o.Machine))
	le.PutUint32(out[20:], uint32(elf.EV_CURRENT))
	le.PutUint64(out[40:], uint64(shoff))
	le.PutUint16(out[52:], ehdrSize)
	le.PutUint16(out[58:], shdrSize)
	le.PutUint16(out[60:], uint16(len(sections)+1))
	le.PutUint16(out[62:], uint16(len(sections)))
	return out
}
