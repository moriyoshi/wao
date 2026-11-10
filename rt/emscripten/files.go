package emscripten

import (
	"errors"
	"io"
)

const maxDescriptors = 4096

// openFile is an open file description; duplicated descriptors share one.
type openFile struct {
	file  File // nil for a standard stream
	path  string
	flags int32
	pos   int64
	refs  int
	// stream is the standard stream number, or -1.
	stream int
	isDir  bool
	// entries is a directory's snapshot, taken on the first listing.
	entries []dirent
}

func (f *openFile) accessMode() int32 { return f.flags & OpenAccessMode }

type descriptors struct {
	config *Config
	open   map[int32]*openFile
}

func newDescriptors(config *Config) *descriptors {
	d := &descriptors{config: config, open: map[int32]*openFile{}}
	for fd, flags := range []int32{OpenRead, OpenWrite, OpenWrite} {
		d.open[int32(fd)] = &openFile{path: "/dev/tty", flags: flags, refs: 1, stream: fd}
	}
	return d
}

func (d *descriptors) get(fd int32) (*openFile, error) {
	if f := d.open[fd]; f != nil {
		return f, nil
	}
	return nil, EBADF
}

// add installs f at the lowest free descriptor at or above min.
func (d *descriptors) add(f *openFile, min int32) (int32, error) {
	for fd := min; fd < maxDescriptors; fd++ {
		if d.open[fd] == nil {
			d.open[fd] = f
			f.refs++
			return fd, nil
		}
	}
	return 0, EMFILE
}

func (d *descriptors) close(fd int32) error {
	f, err := d.get(fd)
	if err != nil {
		return err
	}
	delete(d.open, fd)
	f.refs--
	if f.refs == 0 && f.file != nil {
		return f.file.Close()
	}
	return nil
}

func (d *descriptors) writer(stream int) io.Writer {
	if stream == 1 {
		return d.config.Stdout
	}
	return d.config.Stderr
}

// readAt reads into p at off, or at the file position when off is negative.
func (d *descriptors) readAt(f *openFile, p []byte, off int64) (int, error) {
	if f.accessMode() == OpenWrite {
		return 0, EBADF
	}
	if f.stream >= 0 {
		if off >= 0 {
			return 0, ESPIPE
		}
		if d.config.Stdin == nil || f.stream != 0 {
			return 0, nil
		}
		n, err := d.config.Stdin.Read(p)
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil && n == 0 {
			return 0, EIO
		}
		return n, nil
	}
	if f.isDir {
		return 0, EISDIR
	}
	if e, ok := f.file.(*pipeEnd); ok {
		if off >= 0 {
			return 0, ESPIPE
		}
		return e.read(p)
	}
	at := off
	if off < 0 {
		at = f.pos
	}
	n, err := f.file.ReadAt(p, at)
	if err != nil && !errors.Is(err, io.EOF) && n == 0 {
		return 0, err
	}
	if off < 0 {
		f.pos += int64(n)
	}
	return n, nil
}

// writeAt writes p at off, or at the file position when off is negative.
func (d *descriptors) writeAt(f *openFile, p []byte, off int64) (int, error) {
	if f.accessMode() == OpenRead {
		return 0, EBADF
	}
	if f.stream >= 0 {
		if off >= 0 {
			return 0, ESPIPE
		}
		w := d.writer(f.stream)
		if w == nil {
			return len(p), nil
		}
		n, err := w.Write(p)
		if err != nil && n == 0 {
			return 0, EIO
		}
		return n, nil
	}
	if f.isDir {
		return 0, EISDIR
	}
	if e, ok := f.file.(*pipeEnd); ok {
		if off >= 0 {
			return 0, ESPIPE
		}
		return e.writeTo(p)
	}
	at := off
	if off < 0 {
		if f.flags&OpenAppend != 0 {
			st, err := f.file.Stat()
			if err != nil {
				return 0, err
			}
			f.pos = st.Size
		}
		at = f.pos
	}
	n, err := f.file.WriteAt(p, at)
	if err != nil && n == 0 {
		return 0, err
	}
	if off < 0 {
		f.pos += int64(n)
	}
	return n, nil
}

func (d *descriptors) seek(f *openFile, offset int64, whence int32) (int64, error) {
	if _, ok := f.file.(*pipeEnd); ok || f.stream >= 0 {
		return 0, ESPIPE
	}
	switch whence {
	case 0:
	case 1:
		offset += f.pos
	case 2:
		if !f.isDir {
			st, err := f.file.Stat()
			if err != nil {
				return 0, err
			}
			offset += st.Size
		}
	default:
		return 0, EINVAL
	}
	if offset < 0 {
		return 0, EINVAL
	}
	f.pos = offset
	if offset == 0 && whence == 0 {
		f.entries = nil
	}
	return offset, nil
}
