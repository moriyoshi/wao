// Package container wraps Wasm modules in go-gettable .syso files.
//
// The file is an ELF relocatable with no machine type and the module in one
// non-loaded section. Go distributes any .syso with its module, while the
// filename suffix pairs an OS and an architecture no toolchain targets, so the
// file never reaches a linker.
package container

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// Suffix is the filename ending of a container.
	Suffix = "_wasip1_armbe.syso"
	// Section names the ELF section holding the module.
	Section = ".wao.wasm"

	wasmMagic = "\x00asm"
	ehdrSize  = 64
	shdrSize  = 64
)

// ErrNotContainer means the data is not a wao container.
var ErrNotContainer = errors.New("not a wao container")

// Pack wraps a Wasm module. The output depends only on the module.
func Pack(module []byte) []byte {
	le := binary.LittleEndian
	names := []byte("\x00" + Section + "\x00.shstrtab\x00")
	nameOffset, shstrtabOffset := uint32(1), uint32(len(Section)+2)

	out := make([]byte, ehdrSize, ehdrSize+len(module)+len(names)+7+3*shdrSize)
	moduleAt := len(out)
	out = append(out, module...)
	namesAt := len(out)
	out = append(out, names...)
	out = append(out, make([]byte, -len(out)&7)...)
	shoff := len(out)

	writeHeader := func(name uint32, kind elf.SectionType, at, size int) {
		var h [shdrSize]byte
		le.PutUint32(h[0:], name)
		le.PutUint32(h[4:], uint32(kind))
		le.PutUint64(h[24:], uint64(at))
		le.PutUint64(h[32:], uint64(size))
		le.PutUint64(h[48:], 1)
		out = append(out, h[:]...)
	}
	out = append(out, make([]byte, shdrSize)...)
	writeHeader(nameOffset, elf.SHT_PROGBITS, moduleAt, len(module))
	writeHeader(shstrtabOffset, elf.SHT_STRTAB, namesAt, len(names))

	copy(out, "\x7fELF")
	out[4], out[5], out[6] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)
	le.PutUint16(out[16:], uint16(elf.ET_REL))
	le.PutUint16(out[18:], uint16(elf.EM_NONE))
	le.PutUint32(out[20:], uint32(elf.EV_CURRENT))
	le.PutUint64(out[40:], uint64(shoff))
	le.PutUint16(out[52:], ehdrSize)
	le.PutUint16(out[58:], shdrSize)
	le.PutUint16(out[60:], 3)
	le.PutUint16(out[62:], 2)
	return out
}

// Extract returns the module held by a container. It checks the container's
// shape, not the module's validity.
func Extract(data []byte) ([]byte, error) {
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotContainer, err)
	}
	defer f.Close()
	if f.Type != elf.ET_REL || f.Machine != elf.EM_NONE {
		return nil, fmt.Errorf("%w: ELF type %v, machine %v", ErrNotContainer, f.Type, f.Machine)
	}
	section := f.Section(Section)
	if section == nil {
		return nil, fmt.Errorf("%w: no %s section", ErrNotContainer, Section)
	}
	if section.Type != elf.SHT_PROGBITS || section.Flags&elf.SHF_ALLOC != 0 {
		return nil, fmt.Errorf("%w: %s section is not plain non-loaded data", ErrNotContainer, Section)
	}
	module, err := section.Data()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotContainer, err)
	}
	if !bytes.HasPrefix(module, []byte(wasmMagic)) {
		return nil, fmt.Errorf("%w: %s section does not hold Wasm", ErrNotContainer, Section)
	}
	return module, nil
}
