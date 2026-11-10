package emscripten

import (
	"crypto/rand"
	"time"
)

func putStrings(m *Module, table, buffer uint32, values []string) {
	for i, v := range values {
		m.putU32(table+uint32(i)*4, buffer)
		copy(m.mem(buffer, uint32(len(v))+1), v+"\x00")
		buffer += uint32(len(v)) + 1
	}
}

func putSizes(m *Module, count, size uint32, values []string) {
	total := 0
	for _, v := range values {
		total += len(v) + 1
	}
	m.putU32(count, uint32(len(values)))
	m.putU32(size, uint32(total))
}

func (m *Module) argv() []string { return append([]string{m.config.Program}, m.config.Args...) }

func wasiArgsSizes(m *Module, a []uint64) error {
	putSizes(m, uint32(a[0]), uint32(a[1]), m.argv())
	return nil
}

func wasiArgs(m *Module, a []uint64) error {
	putStrings(m, uint32(a[0]), uint32(a[1]), m.argv())
	return nil
}

func wasiEnvironSizes(m *Module, a []uint64) error {
	putSizes(m, uint32(a[0]), uint32(a[1]), m.config.Env)
	return nil
}

func wasiEnviron(m *Module, a []uint64) error {
	putStrings(m, uint32(a[0]), uint32(a[1]), m.config.Env)
	return nil
}

func wasiClockTime(m *Module, a []uint64) error {
	clock := uint32(a[0])
	if clock > 3 {
		return EINVAL
	}
	if clock == 0 {
		m.putU64(uint32(a[2]), uint64(time.Now().UnixNano()))
	} else {
		m.putU64(uint32(a[2]), uint64(time.Since(m.start)))
	}
	return nil
}

func wasiClockRes(m *Module, a []uint64) error {
	clock := uint32(a[0])
	if clock > 3 {
		return EINVAL
	}
	if clock == 0 {
		m.putU64(uint32(a[1]), 1_000_000)
	} else {
		m.putU64(uint32(a[1]), 1000)
	}
	return nil
}

func wasiRandom(m *Module, a []uint64) error {
	rand.Read(m.mem(uint32(a[0]), uint32(a[1])))
	return nil
}

func wasiClose(m *Module, a []uint64) error { return m.files.close(int32(a[0])) }

// vectors applies do to each iovec until one transfers less than it asked for.
func (m *Module) vectors(iov, count, result uint32, do func(p []byte) (int, error)) error {
	var total uint32
	for i := uint32(0); i < count; i++ {
		base := m.getU32(iov + i*8)
		length := m.getU32(iov + i*8 + 4)
		n, err := do(m.mem(base, length))
		if err != nil {
			return err
		}
		total += uint32(n)
		if uint32(n) < length {
			break
		}
	}
	m.putU32(result, total)
	return nil
}

func wasiRead(m *Module, a []uint64) error {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return err
	}
	return m.vectors(uint32(a[1]), uint32(a[2]), uint32(a[3]), func(p []byte) (int, error) { return m.files.readAt(f, p, -1) })
}

func wasiWrite(m *Module, a []uint64) error {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return err
	}
	return m.vectors(uint32(a[1]), uint32(a[2]), uint32(a[3]), func(p []byte) (int, error) { return m.files.writeAt(f, p, -1) })
}

func wasiPread(m *Module, a []uint64) error {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return err
	}
	offset := int64(a[3])
	if offset < 0 {
		return EINVAL
	}
	return m.vectors(uint32(a[1]), uint32(a[2]), uint32(a[4]), func(p []byte) (int, error) {
		n, err := m.files.readAt(f, p, offset)
		offset += int64(n)
		return n, err
	})
}

func wasiPwrite(m *Module, a []uint64) error {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return err
	}
	offset := int64(a[3])
	if offset < 0 {
		return EINVAL
	}
	return m.vectors(uint32(a[1]), uint32(a[2]), uint32(a[4]), func(p []byte) (int, error) {
		n, err := m.files.writeAt(f, p, offset)
		offset += int64(n)
		return n, err
	})
}

func wasiSeek(m *Module, a []uint64) error {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return err
	}
	pos, err := m.files.seek(f, int64(a[1]), int32(a[2]))
	if err != nil {
		return err
	}
	m.putU64(uint32(a[3]), uint64(pos))
	return nil
}

func wasiSync(m *Module, a []uint64) error {
	f, err := m.files.get(int32(a[0]))
	if err != nil || f.file == nil {
		return err
	}
	return f.file.Sync()
}

func wasiFdstat(m *Module, a []uint64) error {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return err
	}
	// WASI file types: 2 character device, 3 directory, 4 regular file.
	kind := uint8(4)
	if f.stream >= 0 {
		kind = 2
	} else if f.isDir {
		kind = 3
	}
	buf := uint32(a[1])
	m.putU8(buf, kind)
	m.putU16(buf+2, 0)
	m.putU64(buf+8, 0)
	m.putU64(buf+16, 0)
	return nil
}
