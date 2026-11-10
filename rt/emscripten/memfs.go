package emscripten

import (
	"crypto/rand"
	"io"
	"path"
	"strings"
	"time"
)

const maxSymlinks = 40

type memNode struct {
	mode                uint32
	ino                 uint64
	data                []byte
	target              string
	children            map[string]*memNode
	names               []string // creation order, as Emscripten lists directories
	device              device
	atime, mtime, ctime time.Time
}

// device is the behaviour of a node under /dev.
type device interface {
	read(p []byte) int
}

type nullDevice struct{}

func (nullDevice) read([]byte) int { return 0 }

type randomDevice struct{}

func (randomDevice) read(p []byte) int {
	rand.Read(p)
	return len(p)
}

// DefaultMemFSLimit is a new MemFS's limit on the bytes all its files hold.
const DefaultMemFSLimit = 1 << 31

// MemFS is an in-memory filesystem, the equivalent of Emscripten's MEMFS.
type MemFS struct {
	// Limit bounds the bytes all files hold, so a guest cannot exhaust the
	// program's memory with one large write or truncate. Past it, operations
	// fail with ENOSPC.
	Limit int64
	root  *memNode
	next  uint64
	used  int64
}

// NewMemFS returns a filesystem holding the directories Emscripten creates and
// the /dev/null, /dev/random and /dev/urandom devices.
func NewMemFS() *MemFS {
	fs := &MemFS{Limit: DefaultMemFSLimit}
	fs.root = fs.newNode(ModeDir | 0o777)
	for _, dir := range []string{"/tmp", "/home", "/home/web_user", "/dev"} {
		fs.Mkdir(dir, 0o777)
	}
	dev, _, _ := fs.lookup("/dev", true)
	for name, d := range map[string]device{"null": nullDevice{}, "random": randomDevice{}, "urandom": randomDevice{}} {
		n := fs.newNode(ModeChar | 0o666)
		n.device = d
		link(dev, name, n)
	}
	return fs
}

func (fs *MemFS) newNode(mode uint32) *memNode {
	fs.next++
	now := time.Now()
	n := &memNode{mode: mode, ino: fs.next, atime: now, mtime: now, ctime: now}
	if mode&ModeType == ModeDir {
		n.children = map[string]*memNode{}
	}
	return n
}

func (n *memNode) isDir() bool { return n.mode&ModeType == ModeDir }

func link(dir *memNode, name string, n *memNode) {
	dir.children[name] = n
	dir.names = append(dir.names, name)
	dir.mtime = time.Now()
}

func unlink(dir *memNode, name string) {
	delete(dir.children, name)
	for i, have := range dir.names {
		if have == name {
			dir.names = append(dir.names[:i], dir.names[i+1:]...)
			break
		}
	}
	dir.mtime = time.Now()
}

// walk resolves p and returns the final node, which is nil if only the last
// component is missing, with its parent directory and name.
func (fs *MemFS) walk(p string, follow bool, depth int) (node, parent *memNode, name string, err error) {
	if depth > maxSymlinks {
		return nil, nil, "", ELOOP
	}
	current := fs.root
	parent, name = fs.root, ""
	parts := strings.Split(strings.Trim(p, "/"), "/")
	if p == "/" {
		parts = nil
	}
	for i, part := range parts {
		if len(part) > 255 {
			return nil, nil, "", ENAMETOOLONG
		}
		if !current.isDir() {
			return nil, nil, "", ENOTDIR
		}
		parent, name = current, part
		child := current.children[part]
		last := i == len(parts)-1
		if child == nil {
			if last {
				return nil, parent, name, nil
			}
			return nil, nil, "", ENOENT
		}
		if child.mode&ModeType == ModeSymlink && (!last || follow) {
			target := child.target
			if !strings.HasPrefix(target, "/") {
				target = path.Join("/", strings.Join(parts[:i], "/"), target)
			}
			rest := strings.Join(parts[i+1:], "/")
			return fs.walk(path.Join(target, rest), follow, depth+1)
		}
		current = child
	}
	return current, parent, name, nil
}

// lookup resolves p, which must exist.
func (fs *MemFS) lookup(p string, follow bool) (*memNode, *memNode, error) {
	node, parent, _, err := fs.walk(p, follow, 0)
	if err != nil {
		return nil, nil, err
	}
	if node == nil {
		return nil, nil, ENOENT
	}
	return node, parent, nil
}

func (n *memNode) stat() Stat {
	st := Stat{Mode: n.mode, Size: int64(len(n.data)), Ino: n.ino, Nlink: 1, Atime: n.atime, Mtime: n.mtime, Ctime: n.ctime}
	switch n.mode & ModeType {
	case ModeDir:
		st.Size = 4096
	case ModeSymlink:
		st.Size = int64(len(n.target))
	}
	return st
}

func (fs *MemFS) resize(n *memNode, size int64) error {
	old := int64(len(n.data))
	if size > old && size-old > fs.Limit-fs.used {
		return ENOSPC
	}
	if size <= old {
		clear(n.data[size:])
		n.data = n.data[:size]
	} else {
		n.data = append(n.data, make([]byte, size-old)...)
	}
	fs.used += size - old
	n.mtime, n.ctime = time.Now(), time.Now()
	return nil
}

// Open implements FS.
func (fs *MemFS) Open(p string, flags int32, mode uint32) (File, error) {
	follow := flags&OpenNoFollow == 0
	node, parent, name, err := fs.walk(p, follow, 0)
	if err != nil {
		return nil, err
	}
	switch {
	case node == nil && flags&OpenCreate == 0:
		return nil, ENOENT
	case node == nil:
		if parent == nil || name == "" {
			return nil, EEXIST
		}
		node = fs.newNode(ModeRegular | mode&0o7777)
		link(parent, name, node)
	case flags&OpenCreate != 0 && flags&OpenExclusive != 0:
		return nil, EEXIST
	default:
		if node.mode&ModeType == ModeSymlink {
			return nil, ELOOP
		}
		if node.isDir() && (flags&OpenAccessMode != OpenRead || flags&OpenTruncate != 0) {
			return nil, EISDIR
		}
		if err := checkAccess(node.mode, flags); err != nil {
			return nil, err
		}
	}
	if flags&OpenDirectory != 0 && !node.isDir() {
		return nil, ENOTDIR
	}
	if flags&OpenTruncate != 0 && !node.isDir() {
		if err := fs.resize(node, 0); err != nil {
			return nil, err
		}
	}
	return &memFile{fs, node}, nil
}

func checkAccess(mode uint32, flags int32) error {
	access := flags & OpenAccessMode
	if access != OpenWrite && mode&0o444 == 0 {
		return EACCES
	}
	if (access != OpenRead || flags&OpenTruncate != 0) && mode&0o222 == 0 {
		return EACCES
	}
	return nil
}

// Stat implements FS.
func (fs *MemFS) Stat(p string) (Stat, error) {
	node, _, err := fs.lookup(p, true)
	if err != nil {
		return Stat{}, err
	}
	return node.stat(), nil
}

// Lstat implements FS.
func (fs *MemFS) Lstat(p string) (Stat, error) {
	node, _, err := fs.lookup(p, false)
	if err != nil {
		return Stat{}, err
	}
	return node.stat(), nil
}

// creatable resolves the location of a new node.
func (fs *MemFS) creatable(p string) (*memNode, string, error) {
	node, parent, name, err := fs.walk(p, false, 0)
	if err != nil {
		return nil, "", err
	}
	if node != nil {
		return nil, "", EEXIST
	}
	return parent, name, nil
}

// Mkdir implements FS.
func (fs *MemFS) Mkdir(p string, mode uint32) error {
	parent, name, err := fs.creatable(p)
	if err != nil {
		return err
	}
	link(parent, name, fs.newNode(ModeDir|mode&0o7777))
	return nil
}

// Unlink implements FS.
func (fs *MemFS) Unlink(p string) error {
	node, parent, name, err := fs.walk(p, false, 0)
	if err != nil {
		return err
	}
	if node == nil {
		return ENOENT
	}
	if node.isDir() {
		return EISDIR
	}
	unlink(parent, name)
	fs.used -= int64(len(node.data))
	return nil
}

// Rmdir implements FS.
func (fs *MemFS) Rmdir(p string) error {
	node, parent, name, err := fs.walk(p, false, 0)
	if err != nil {
		return err
	}
	if node == nil {
		return ENOENT
	}
	if !node.isDir() {
		return ENOTDIR
	}
	if node == fs.root {
		return EINVAL
	}
	if len(node.children) != 0 {
		return ENOTEMPTY
	}
	unlink(parent, name)
	return nil
}

// Rename implements FS.
func (fs *MemFS) Rename(from, to string) error {
	node, oldParent, oldName, err := fs.walk(from, false, 0)
	if err != nil {
		return err
	}
	if node == nil {
		return ENOENT
	}
	target, newParent, newName, err := fs.walk(to, false, 0)
	if err != nil {
		return err
	}
	if target == node {
		return nil
	}
	if node.isDir() && (to == from || strings.HasPrefix(to, strings.TrimSuffix(from, "/")+"/")) {
		return EINVAL
	}
	if target != nil {
		switch {
		case target.isDir() && !node.isDir():
			return EISDIR
		case !target.isDir() && node.isDir():
			return ENOTDIR
		case target.isDir() && len(target.children) != 0:
			return ENOTEMPTY
		}
		unlink(newParent, newName)
		fs.used -= int64(len(target.data))
	}
	unlink(oldParent, oldName)
	link(newParent, newName, node)
	node.ctime = time.Now()
	return nil
}

// ReadDir implements FS.
func (fs *MemFS) ReadDir(p string) ([]DirEntry, error) {
	node, _, err := fs.lookup(p, true)
	if err != nil {
		return nil, err
	}
	if !node.isDir() {
		return nil, ENOTDIR
	}
	entries := make([]DirEntry, len(node.names))
	for i, name := range node.names {
		child := node.children[name]
		entries[i] = DirEntry{Name: name, Mode: child.mode & ModeType, Ino: child.ino}
	}
	return entries, nil
}

// Symlink implements FS.
func (fs *MemFS) Symlink(target, p string) error {
	parent, name, err := fs.creatable(p)
	if err != nil {
		return err
	}
	n := fs.newNode(ModeSymlink | 0o777)
	n.target = target
	link(parent, name, n)
	return nil
}

// Readlink implements FS.
func (fs *MemFS) Readlink(p string) (string, error) {
	node, _, err := fs.lookup(p, false)
	if err != nil {
		return "", err
	}
	if node.mode&ModeType != ModeSymlink {
		return "", EINVAL
	}
	return node.target, nil
}

// Chmod implements FS.
func (fs *MemFS) Chmod(p string, mode uint32) error {
	node, _, err := fs.lookup(p, true)
	if err != nil {
		return err
	}
	node.mode = node.mode&ModeType | mode&0o7777
	node.ctime = time.Now()
	return nil
}

// Truncate implements FS.
func (fs *MemFS) Truncate(p string, size int64) error {
	node, _, err := fs.lookup(p, true)
	if err != nil {
		return err
	}
	if node.isDir() {
		return EISDIR
	}
	if node.mode&0o222 == 0 {
		return EACCES
	}
	return fs.resize(node, size)
}

// Utimes implements FS.
func (fs *MemFS) Utimes(p string, atime, mtime *time.Time) error {
	node, _, err := fs.lookup(p, true)
	if err != nil {
		return err
	}
	if atime != nil {
		node.atime = *atime
	}
	if mtime != nil {
		node.mtime = *mtime
	}
	return nil
}

// WriteFile creates or replaces a regular file, creating its parents, so a
// program can populate the filesystem before starting a guest.
func (fs *MemFS) WriteFile(p string, data []byte) error {
	p = path.Clean("/" + p)
	parts := strings.Split(strings.Trim(path.Dir(p), "/"), "/")
	dir := ""
	for _, part := range parts {
		if part == "" {
			continue
		}
		dir += "/" + part
		if err := fs.Mkdir(dir, 0o777); err != nil && err != EEXIST {
			return err
		}
	}
	f, err := fs.Open(p, OpenWrite|OpenCreate|OpenTruncate, 0o666)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteAt(data, 0)
	return err
}

// ReadFile returns a regular file's contents.
func (fs *MemFS) ReadFile(p string) ([]byte, error) {
	node, _, err := fs.lookup(path.Clean("/"+p), true)
	if err != nil {
		return nil, err
	}
	if node.isDir() {
		return nil, EISDIR
	}
	return append([]byte(nil), node.data...), nil
}

type memFile struct {
	fs   *MemFS
	node *memNode
}

// ReadAt implements File.
func (f *memFile) ReadAt(p []byte, off int64) (int, error) {
	n := f.node
	if n.device != nil {
		return n.device.read(p), nil
	}
	if n.isDir() {
		return 0, EISDIR
	}
	if off >= int64(len(n.data)) {
		return 0, io.EOF
	}
	return copy(p, n.data[off:]), nil
}

// WriteAt implements File.
func (f *memFile) WriteAt(p []byte, off int64) (int, error) {
	n := f.node
	if n.device != nil {
		return len(p), nil
	}
	if n.isDir() {
		return 0, EISDIR
	}
	if end := off + int64(len(p)); end > int64(len(n.data)) {
		if err := f.fs.resize(n, end); err != nil {
			return 0, err
		}
	}
	copy(n.data[off:], p)
	n.mtime, n.ctime = time.Now(), time.Now()
	return len(p), nil
}

// Truncate implements File.
func (f *memFile) Truncate(size int64) error {
	if f.node.isDir() {
		return EISDIR
	}
	if f.node.device == nil {
		return f.fs.resize(f.node, size)
	}
	return nil
}

// Stat implements File.
func (f *memFile) Stat() (Stat, error) { return f.node.stat(), nil }

// Sync implements File.
func (f *memFile) Sync() error { return nil }

// Close implements File.
func (f *memFile) Close() error { return nil }
