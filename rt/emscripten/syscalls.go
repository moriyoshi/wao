package emscripten

import (
	"path"
	"strings"
	"time"
)

const (
	atFDCWD           = -100
	atSymlinkNoFollow = 256
	atRemoveDir       = 512
	atEmptyPath       = 4096

	direntSize = 280

	utimeNow  = 0x3fffffff
	utimeOmit = 0x3ffffffe
)

// resolve turns a path argument into an absolute, clean path.
func (m *Module) resolve(dirfd int32, ptr uint32, allowEmpty bool) (string, error) {
	p := m.cstring(ptr)
	if strings.HasPrefix(p, "/") {
		return path.Clean(p), nil
	}
	dir := m.cwd
	if dirfd != atFDCWD {
		f, err := m.files.get(dirfd)
		if err != nil {
			return "", err
		}
		dir = f.path
	}
	if p == "" {
		if !allowEmpty {
			return "", ENOENT
		}
		return dir, nil
	}
	return path.Join(dir, p), nil
}

func (m *Module) statOf(f *openFile) (Stat, error) {
	if f.stream >= 0 {
		return Stat{Mode: ModeChar | 0o620, Nlink: 1}, nil
	}
	return f.file.Stat()
}

func (m *Module) writeStat(buf uint32, st Stat) {
	m.putU32(buf, 1)
	m.putU32(buf+4, st.Mode)
	m.putU32(buf+8, st.Nlink)
	m.putU32(buf+12, 0)
	m.putU32(buf+16, 0)
	m.putU32(buf+20, 0)
	m.putU64(buf+24, uint64(st.Size))
	m.putU32(buf+32, 4096)
	m.putU32(buf+36, uint32((st.Size+4095)/4096))
	for i, t := range []time.Time{st.Atime, st.Mtime, st.Ctime} {
		offset := buf + 40 + uint32(i)*16
		m.putU64(offset, uint64(t.Unix()))
		m.putU32(offset+8, uint32(t.Nanosecond()))
	}
	m.putU64(buf+88, st.Ino)
}

func sysChdir(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(atFDCWD, uint32(a[0]), false)
	if err != nil {
		return 0, err
	}
	return m.chdir(p)
}

func (m *Module) chdir(p string) (int32, error) {
	st, err := m.config.FS.Stat(p)
	if err != nil {
		return 0, err
	}
	if st.Mode&ModeType != ModeDir {
		return 0, ENOTDIR
	}
	m.cwd = p
	return 0, nil
}

func sysFchdir(m *Module, a []uint64) (int32, error) {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return 0, err
	}
	return m.chdir(f.path)
}

func sysChmod(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(atFDCWD, uint32(a[0]), false)
	if err != nil {
		return 0, err
	}
	return 0, m.config.FS.Chmod(p, uint32(a[1]))
}

func sysFchmod(m *Module, a []uint64) (int32, error) {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return 0, err
	}
	return 0, m.config.FS.Chmod(f.path, uint32(a[1]))
}

// sysFchown accepts a change of owner and ignores it: a guest has no users.
func sysFchown(m *Module, a []uint64) (int32, error) {
	_, err := m.files.get(int32(a[0]))
	return 0, err
}

func sysUserID(*Module, []uint64) (int32, error) { return 0, nil }

func sysFchmodat(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(int32(a[0]), uint32(a[1]), false)
	if err != nil {
		return 0, err
	}
	return 0, m.config.FS.Chmod(p, uint32(a[2]))
}

func sysRmdir(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(atFDCWD, uint32(a[0]), false)
	if err != nil {
		return 0, err
	}
	return 0, m.config.FS.Rmdir(p)
}

func sysDup(m *Module, a []uint64) (int32, error) {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return 0, err
	}
	return m.files.add(f, 0)
}

func sysDup3(m *Module, a []uint64) (int32, error) {
	oldfd, newfd := int32(a[0]), int32(a[1])
	if oldfd == newfd || int32(a[2])&^0o2000000 != 0 {
		return 0, EINVAL
	}
	f, err := m.files.get(oldfd)
	if err != nil {
		return 0, err
	}
	if newfd < 0 || newfd >= maxDescriptors {
		return 0, EBADF
	}
	if m.files.open[newfd] != nil {
		m.files.close(newfd)
	}
	return m.files.add(f, newfd)
}

// ioctl request numbers.
const (
	tcgets     = 21505
	tcsets     = 21506
	tcsetsw    = 21507
	tcsetsf    = 21508
	tcgeta     = 21509
	tcseta     = 21510
	tcsetaw    = 21511
	tcsetaf    = 21512
	tcflsh     = 21515
	tiocgpgrp  = 21519
	tiocspgrp  = 21520
	tiocgwinsz = 21523
	tiocswinsz = 21524
	fionread   = 21531
	fionbio    = 21537
)

// sysIoctl presents the standard streams as terminals, as Emscripten does.
// musl line-buffers stdout only when it is a terminal.
func sysIoctl(m *Module, a []uint64) (int32, error) {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return 0, err
	}
	tty := f.stream >= 0
	switch uint32(a[1]) {
	case tcgets, tcgeta, tcsets, tcsetsw, tcsetsf, tcseta, tcsetaw, tcsetaf, tcflsh, tiocswinsz:
		if !tty {
			return 0, ENOTTY
		}
		return 0, nil
	case tiocgpgrp:
		if !tty {
			return 0, ENOTTY
		}
		m.putU32(m.getU32(uint32(a[2])), 0)
		return 0, nil
	case tiocspgrp:
		if !tty {
			return 0, ENOTTY
		}
		return 0, EINVAL
	case tiocgwinsz:
		if !tty {
			return 0, ENOTTY
		}
		argp := m.getU32(uint32(a[2]))
		m.putU16(argp, 24)
		m.putU16(argp+2, 80)
		return 0, nil
	case fionread, fionbio:
		return 0, ENOTTY
	}
	return 0, EINVAL
}

func sysGetcwd(m *Module, a []uint64) (int32, error) {
	size := uint32(a[1])
	if size == 0 {
		return 0, EINVAL
	}
	if size < uint32(len(m.cwd))+1 {
		return 0, ERANGE
	}
	m.putString(uint32(a[0]), m.cwd, size)
	return int32(len(m.cwd)) + 1, nil
}

func sysTruncate(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(atFDCWD, uint32(a[0]), false)
	if err != nil {
		return 0, err
	}
	if int64(a[1]) < 0 {
		return 0, EINVAL
	}
	return 0, m.config.FS.Truncate(p, int64(a[1]))
}

func sysFtruncate(m *Module, a []uint64) (int32, error) {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return 0, err
	}
	if f.accessMode() == OpenRead || int64(a[1]) < 0 || f.file == nil {
		return 0, EINVAL
	}
	return 0, f.file.Truncate(int64(a[1]))
}

func (m *Module) statPath(p string, follow bool, buf uint32) (int32, error) {
	var st Stat
	var err error
	if follow {
		st, err = m.config.FS.Stat(p)
	} else {
		st, err = m.config.FS.Lstat(p)
	}
	if err != nil {
		return 0, err
	}
	m.writeStat(buf, st)
	return 0, nil
}

func sysStat(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(atFDCWD, uint32(a[0]), false)
	if err != nil {
		return 0, err
	}
	return m.statPath(p, true, uint32(a[1]))
}

func sysLstat(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(atFDCWD, uint32(a[0]), false)
	if err != nil {
		return 0, err
	}
	return m.statPath(p, false, uint32(a[1]))
}

func sysFstat(m *Module, a []uint64) (int32, error) {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return 0, err
	}
	st, err := m.statOf(f)
	if err != nil {
		return 0, err
	}
	m.writeStat(uint32(a[1]), st)
	return 0, nil
}

func sysNewfstatat(m *Module, a []uint64) (int32, error) {
	flags := int32(a[3])
	p, err := m.resolve(int32(a[0]), uint32(a[1]), flags&atEmptyPath != 0)
	if err != nil {
		return 0, err
	}
	return m.statPath(p, flags&atSymlinkNoFollow == 0, uint32(a[2]))
}

// dirent is one listed entry, with "." and ".." included.
type dirent struct {
	name string
	kind uint8
	ino  uint64
}

func direntKind(mode uint32) uint8 {
	switch mode & ModeType {
	case ModeDir:
		return 4
	case ModeSymlink:
		return 10
	case ModeChar:
		return 2
	}
	return 8
}

func (m *Module) listDirectory(f *openFile) error {
	if !f.isDir {
		return ENOTDIR
	}
	list, err := m.config.FS.ReadDir(f.path)
	if err != nil {
		return err
	}
	self, err := f.file.Stat()
	if err != nil {
		return err
	}
	parent, err := m.config.FS.Stat(path.Dir(f.path))
	if err != nil {
		return err
	}
	f.entries = []dirent{{".", 4, self.Ino}, {"..", 4, parent.Ino}}
	for _, e := range list {
		f.entries = append(f.entries, dirent{e.Name, direntKind(e.Mode), e.Ino})
	}
	return nil
}

func sysGetdents(m *Module, a []uint64) (int32, error) {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return 0, err
	}
	if f.entries == nil {
		if err := m.listDirectory(f); err != nil {
			return 0, err
		}
	}
	buf, count := uint32(a[1]), uint32(a[2])
	index := f.pos / direntSize
	var written uint32
	for ; index < int64(len(f.entries)) && written+direntSize <= count; index++ {
		e := &f.entries[index]
		at := buf + written
		m.putU64(at, e.ino)
		m.putU64(at+8, uint64((index+1)*direntSize))
		m.putU16(at+16, direntSize)
		m.putU8(at+18, e.kind)
		m.putString(at+19, e.name, 256)
		written += direntSize
	}
	f.pos = index * direntSize
	return int32(written), nil
}

// fcntl commands.
const (
	fDupFD  = 0
	fGetFD  = 1
	fSetFD  = 2
	fGetFL  = 3
	fSetFL  = 4
	fGetLK  = 12
	fSetLK  = 13
	fSetLKW = 14

	statusFlags = OpenAppend | 2048 | 8192 | 16384 | 262144 // append, nonblock, async, direct, noatime
)

func sysFcntl(m *Module, a []uint64) (int32, error) {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return 0, err
	}
	switch uint32(a[1]) {
	case fDupFD:
		minimum := int32(m.getU32(uint32(a[2])))
		if minimum < 0 {
			return 0, EINVAL
		}
		return m.files.add(f, minimum)
	case fGetFD, fSetFD:
		return 0, nil
	case fGetFL:
		return f.flags, nil
	case fSetFL:
		arg := int32(m.getU32(uint32(a[2])))
		f.flags = f.flags&^statusFlags | arg&statusFlags
		return 0, nil
	case fGetLK:
		// Always unlocked: a guest is a single process.
		m.putU16(m.getU32(uint32(a[2])), 2)
		return 0, nil
	case fSetLK, fSetLKW:
		return 0, nil
	}
	return 0, EINVAL
}

func sysOpenat(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(int32(a[0]), uint32(a[1]), false)
	if err != nil {
		return 0, err
	}
	flags := int32(a[2])
	var mode uint32
	if a[3] != 0 {
		mode = m.getU32(uint32(a[3]))
	}
	if flags&OpenCreate != 0 {
		mode &^= m.umask
	}
	file, err := m.config.FS.Open(p, flags, mode)
	if err != nil {
		return 0, err
	}
	st, err := file.Stat()
	if err != nil {
		file.Close()
		return 0, err
	}
	f := &openFile{file: file, path: p, stream: -1, isDir: st.Mode&ModeType == ModeDir}
	f.flags = flags &^ (OpenCreate | OpenExclusive | OpenTruncate | OpenNoFollow)
	fd, err := m.files.add(f, 0)
	if err != nil {
		file.Close()
		return 0, err
	}
	return fd, nil
}

func sysMkdirat(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(int32(a[0]), uint32(a[1]), false)
	if err != nil {
		return 0, err
	}
	return 0, m.config.FS.Mkdir(p, uint32(a[2])&^m.umask)
}

func sysUnlinkat(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(int32(a[0]), uint32(a[1]), false)
	if err != nil {
		return 0, err
	}
	switch int32(a[2]) {
	case 0:
		return 0, m.config.FS.Unlink(p)
	case atRemoveDir:
		return 0, m.config.FS.Rmdir(p)
	}
	return 0, EINVAL
}

func sysRenameat(m *Module, a []uint64) (int32, error) {
	from, err := m.resolve(int32(a[0]), uint32(a[1]), false)
	if err != nil {
		return 0, err
	}
	to, err := m.resolve(int32(a[2]), uint32(a[3]), false)
	if err != nil {
		return 0, err
	}
	return 0, m.config.FS.Rename(from, to)
}

func sysSymlinkat(m *Module, a []uint64) (int32, error) {
	target := m.cstring(uint32(a[0]))
	p, err := m.resolve(int32(a[1]), uint32(a[2]), false)
	if err != nil {
		return 0, err
	}
	return 0, m.config.FS.Symlink(target, p)
}

func sysReadlinkat(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(int32(a[0]), uint32(a[1]), false)
	if err != nil {
		return 0, err
	}
	size := int32(a[3])
	if size <= 0 {
		return 0, EINVAL
	}
	target, err := m.config.FS.Readlink(p)
	if err != nil {
		return 0, err
	}
	if int32(len(target)) > size {
		target = target[:size]
	}
	copy(m.mem(uint32(a[2]), uint32(len(target))), target)
	return int32(len(target)), nil
}

func sysFaccessat(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(int32(a[0]), uint32(a[1]), false)
	if err != nil {
		return 0, err
	}
	amode := uint32(a[2])
	if amode&^7 != 0 {
		return 0, EINVAL
	}
	st, err := m.config.FS.Stat(p)
	if err != nil {
		return 0, err
	}
	if amode&4 != 0 && st.Mode&0o444 == 0 || amode&2 != 0 && st.Mode&0o222 == 0 || amode&1 != 0 && st.Mode&0o111 == 0 {
		return 0, EACCES
	}
	return 0, nil
}

func (m *Module) readTimespec(ptr uint32, now time.Time) *time.Time {
	nsec := m.getU32(ptr + 8)
	switch nsec {
	case utimeNow:
		return &now
	case utimeOmit:
		return nil
	}
	sec := int64(m.getU32(ptr)) | int64(m.getU32(ptr+4))<<32
	t := time.Unix(sec, int64(nsec))
	return &t
}

func sysUtimensat(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(int32(a[0]), uint32(a[1]), true)
	if err != nil {
		return 0, err
	}
	now := time.Now()
	atime, mtime := &now, &now
	if times := uint32(a[2]); times != 0 {
		atime = m.readTimespec(times, now)
		mtime = m.readTimespec(times+16, now)
	}
	if atime == nil && mtime == nil {
		return 0, nil
	}
	return 0, m.config.FS.Utimes(p, atime, mtime)
}

func sysUmask(m *Module, a []uint64) (int32, error) {
	old := m.umask
	m.umask = uint32(a[0])
	return int32(old), nil
}

func sysFdatasync(m *Module, a []uint64) (int32, error) {
	_, err := m.files.get(int32(a[0]))
	return 0, err
}

func sysFallocate(m *Module, a []uint64) (int32, error) {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return 0, err
	}
	offset, length := int64(a[2]), int64(a[3])
	if int32(a[1]) != 0 {
		return 0, ENOTSUP
	}
	if offset < 0 || length < 0 {
		return 0, EINVAL
	}
	if f.stream >= 0 {
		return 0, ESPIPE
	}
	st, err := f.file.Stat()
	if err != nil {
		return 0, err
	}
	if end := offset + length; end > st.Size {
		return 0, f.file.Truncate(end)
	}
	return 0, nil
}

func sysFadvise(m *Module, a []uint64) (int32, error) {
	f, err := m.files.get(int32(a[0]))
	if err != nil {
		return 0, err
	}
	if f.stream >= 0 {
		return 0, ESPIPE
	}
	return 0, nil
}

func (m *Module) writeStatfs(buf uint32) {
	m.putU32(buf+4, 4096)
	m.putU32(buf+60, 4096)
	m.putU64(buf+8, 1_000_000)
	m.putU64(buf+16, 500_000)
	m.putU64(buf+24, 500_000)
	m.putU64(buf+32, 1<<20)
	m.putU64(buf+40, 1_000_000)
	m.putU32(buf+48, 42)
	m.putU32(buf+64, 2)
	m.putU32(buf+56, 255)
}

func sysStatfs(m *Module, a []uint64) (int32, error) {
	p, err := m.resolve(atFDCWD, uint32(a[0]), false)
	if err != nil {
		return 0, err
	}
	if _, err := m.config.FS.Stat(p); err != nil {
		return 0, err
	}
	m.writeStatfs(uint32(a[2]))
	return 0, nil
}

func sysFstatfs(m *Module, a []uint64) (int32, error) {
	if _, err := m.files.get(int32(a[0])); err != nil {
		return 0, err
	}
	m.writeStatfs(uint32(a[2]))
	return 0, nil
}

// sysPoll reports every open descriptor as ready; there is nothing to wait on.
func sysPoll(m *Module, a []uint64) (int32, error) {
	const pollIn, pollOut, pollErr, pollHup, pollNval = 1, 4, 8, 16, 32
	var ready int32
	for i := uint32(0); i < uint32(a[1]); i++ {
		at := uint32(a[0]) + i*8
		events := uint32(m.mem(at+4, 2)[0]) | uint32(m.mem(at+5, 1)[0])<<8
		var revents uint32 = pollNval
		if f, err := m.files.get(int32(m.getU32(at))); err == nil {
			ready := uint32(pollIn | pollOut)
			if e, ok := f.file.(*pipeEnd); ok {
				ready = pollOut
				if !e.write {
					ready = 0
					if e.readable() {
						ready = pollIn
					}
				}
			}
			revents = ready & (events | pollErr | pollHup | pollNval)
		}
		if revents != 0 {
			ready++
		}
		m.putU16(at+6, uint16(revents))
	}
	return ready, nil
}
