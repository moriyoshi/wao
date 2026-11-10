package emscripten

// pipe is an in-memory pipe, as the glue's PIPEFS provides. Nothing blocks:
// reading an empty pipe whose write end is open fails with EAGAIN.
type pipe struct {
	buf              []byte
	readers, writers int
}

// pipeEnd is one end of a pipe, held by an open file description.
type pipeEnd struct {
	p     *pipe
	write bool
}

// ModeFIFO is the file type of a pipe.
const ModeFIFO uint32 = 0o010000

func (e *pipeEnd) ReadAt([]byte, int64) (int, error)  { return 0, ESPIPE }
func (e *pipeEnd) WriteAt([]byte, int64) (int, error) { return 0, ESPIPE }
func (e *pipeEnd) Truncate(int64) error               { return EINVAL }
func (e *pipeEnd) Sync() error                        { return EINVAL }

func (e *pipeEnd) Stat() (Stat, error) {
	return Stat{Mode: ModeFIFO | 0o600, Size: int64(len(e.p.buf)), Nlink: 1}, nil
}

func (e *pipeEnd) Close() error {
	if e.write {
		e.p.writers--
	} else {
		e.p.readers--
	}
	return nil
}

func (e *pipeEnd) read(p []byte) (int, error) {
	if len(e.p.buf) == 0 {
		if e.p.writers > 0 {
			return 0, EAGAIN
		}
		return 0, nil
	}
	n := copy(p, e.p.buf)
	e.p.buf = e.p.buf[n:]
	return n, nil
}

func (e *pipeEnd) writeTo(p []byte) (int, error) {
	if e.p.readers == 0 {
		return 0, EPIPE
	}
	e.p.buf = append(e.p.buf, p...)
	return len(p), nil
}

// readable and writable say what poll reports.
func (e *pipeEnd) readable() bool { return len(e.p.buf) != 0 || e.p.writers == 0 }

func sysPipe(m *Module, a []uint64) (int32, error) {
	p := &pipe{readers: 1, writers: 1}
	r := &openFile{file: &pipeEnd{p: p}, path: "pipe:[read]", flags: OpenRead, stream: -1}
	w := &openFile{file: &pipeEnd{p: p, write: true}, path: "pipe:[write]", flags: OpenWrite, stream: -1}
	rfd, err := m.files.add(r, 0)
	if err != nil {
		return 0, err
	}
	wfd, err := m.files.add(w, 0)
	if err != nil {
		m.files.close(rfd)
		return 0, err
	}
	m.putU32(uint32(a[0]), uint32(rfd))
	m.putU32(uint32(a[0])+4, uint32(wfd))
	return 0, nil
}

func init() {
	builtins[moduleEnv+".__syscall_pipe"] = sys("ip", sysPipe)
}
