package emscripten

// File mappings, as the glue's MEMFS implements them: mmap copies the file
// into memory the guest's allocator provides, and a shared, writable mapping
// is written back by msync and munmap. Anonymous mappings never reach here;
// libc serves them from the heap.

const (
	protWrite  = 2
	mapPrivate = 2
	// mmapAlign is the glue's alignment for mapped memory.
	mmapAlign = 1 << 16
)

func (m *Module) mappedFile(fd int32) (*openFile, error) {
	f, err := m.files.get(fd)
	if err != nil {
		return nil, err
	}
	if _, pipe := f.file.(*pipeEnd); pipe || f.file == nil || f.isDir {
		return nil, ENODEV
	}
	return f, nil
}

// mmapJS implements _mmap_js(len, prot, flags, fd, offset, allocated, addr).
func mmapJS(m *Module, a []uint64) (int32, error) {
	length := uint32(a[0])
	f, err := m.mappedFile(int32(a[3]))
	if err != nil {
		return 0, err
	}
	offset := int64(a[4])
	if offset < 0 {
		return 0, EINVAL
	}
	size := uint64(alignUp(uint64(length), mmapAlign))
	if size > 1<<32-mmapAlign {
		return 0, ENOMEM
	}
	if _, ok := m.export("emscripten_builtin_memalign"); !ok {
		return 0, ENOMEM
	}
	ptr, err := m.callExport("emscripten_builtin_memalign", mmapAlign, size)
	if err != nil {
		return 0, err
	}
	if ptr == 0 {
		return 0, ENOMEM
	}
	region := m.mem(uint32(ptr), uint32(size))
	clear(region)
	if _, err := f.file.ReadAt(region[:length], offset); err != nil && errnoOf(err) != EIO {
		return 0, err
	}
	m.putU32(uint32(a[5]), 1)
	m.putU32(uint32(a[6]), uint32(ptr))
	return 0, nil
}

// msync writes a shared mapping back to its file.
func (m *Module) msync(addr, length uint32, flags int32, fd int32, offset int64) (int32, error) {
	f, err := m.mappedFile(fd)
	if err != nil {
		return 0, err
	}
	if flags&mapPrivate != 0 {
		return 0, nil
	}
	if _, err := f.file.WriteAt(m.mem(addr, length), offset); err != nil {
		return 0, err
	}
	return 0, nil
}

// munmapJS implements _munmap_js(addr, len, prot, flags, fd, offset). The
// memory itself is freed by libc.
func munmapJS(m *Module, a []uint64) (int32, error) {
	if int32(a[2])&protWrite == 0 {
		if _, err := m.files.get(int32(a[4])); err != nil {
			return 0, err
		}
		return 0, nil
	}
	return m.msync(uint32(a[0]), uint32(a[1]), int32(a[3]), int32(a[4]), int64(a[5]))
}

// msyncJS implements _msync_js(addr, len, prot, flags, fd, offset).
func msyncJS(m *Module, a []uint64) (int32, error) {
	return m.msync(uint32(a[0]), uint32(a[1]), int32(a[3]), int32(a[4]), int64(a[5]))
}

func init() {
	builtins[moduleEnv+"._mmap_js"] = sys("ipiiijpp", mmapJS)
	builtins[moduleEnv+"._munmap_js"] = sys("ippiiij", munmapJS)
	builtins[moduleEnv+"._msync_js"] = sys("ippiiij", msyncJS)
}
