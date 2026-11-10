package emscripten

import (
	"bytes"
	"encoding/binary"
)

// linear returns the guest's memory; a module may legally not have one.
func (m *Module) linear() []byte {
	if m.in.Memory == nil {
		panic(fault{})
	}
	return m.in.Memory.Bytes()
}

// mem returns n bytes of linear memory at ptr, panicking with fault when they
// are out of range; the import wrapper turns that into EFAULT.
func (m *Module) mem(ptr, n uint32) []byte {
	b := m.linear()
	end := uint64(ptr) + uint64(n)
	if end > uint64(len(b)) {
		panic(fault{})
	}
	return b[ptr:end:end]
}

func (m *Module) cstring(ptr uint32) string {
	b := m.linear()
	if uint64(ptr) >= uint64(len(b)) {
		panic(fault{})
	}
	end := bytes.IndexByte(b[ptr:], 0)
	if end < 0 {
		panic(fault{})
	}
	return string(b[ptr : ptr+uint32(end)])
}

func (m *Module) getU32(ptr uint32) uint32 { return binary.LittleEndian.Uint32(m.mem(ptr, 4)) }

func (m *Module) putU8(ptr uint32, v uint8)   { m.mem(ptr, 1)[0] = v }
func (m *Module) putU16(ptr uint32, v uint16) { binary.LittleEndian.PutUint16(m.mem(ptr, 2), v) }
func (m *Module) putU32(ptr uint32, v uint32) { binary.LittleEndian.PutUint32(m.mem(ptr, 4), v) }
func (m *Module) putU64(ptr uint32, v uint64) { binary.LittleEndian.PutUint64(m.mem(ptr, 8), v) }

// putString writes s and a NUL into a buffer of limit bytes, truncating s.
func (m *Module) putString(ptr uint32, s string, limit uint32) {
	if uint32(len(s))+1 > limit {
		s = s[:limit-1]
	}
	copy(m.mem(ptr, uint32(len(s))+1), s+"\x00")
}
