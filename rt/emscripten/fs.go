package emscripten

import "time"

// File type bits of Stat.Mode.
const (
	ModeType    uint32 = 0o170000
	ModeDir     uint32 = 0o040000
	ModeRegular uint32 = 0o100000
	ModeSymlink uint32 = 0o120000
	ModeChar    uint32 = 0o020000
)

// Open flags, in Emscripten's numbering.
const (
	OpenAccessMode int32 = 0o010000003
	OpenRead       int32 = 0
	OpenWrite      int32 = 1
	OpenReadWrite  int32 = 2
	OpenCreate     int32 = 64
	OpenExclusive  int32 = 128
	OpenTruncate   int32 = 512
	OpenAppend     int32 = 1024
	OpenDirectory  int32 = 65536
	OpenNoFollow   int32 = 131072
)

// Stat describes a file. Mode holds the file type bits and the permissions.
type Stat struct {
	Mode                uint32
	Size                int64
	Ino                 uint64
	Nlink               uint32
	Atime, Mtime, Ctime time.Time
}

// DirEntry is one directory entry. Mode holds the file type bits.
type DirEntry struct {
	Name string
	Mode uint32
	Ino  uint64
}

// File is an open file. ReadAt reports the end of the file with a short read
// or io.EOF.
type File interface {
	ReadAt(p []byte, off int64) (int, error)
	WriteAt(p []byte, off int64) (int, error)
	Truncate(size int64) error
	Stat() (Stat, error)
	Sync() error
	Close() error
}

// FS is the filesystem a guest sees. Paths are absolute and lexically clean.
// Methods report failures with an Errno; any other error reaches the guest as
// EIO.
type FS interface {
	Open(path string, flags int32, mode uint32) (File, error)
	Stat(path string) (Stat, error)
	Lstat(path string) (Stat, error)
	Mkdir(path string, mode uint32) error
	Unlink(path string) error
	Rmdir(path string) error
	Rename(from, to string) error
	ReadDir(path string) ([]DirEntry, error)
	Symlink(target, path string) error
	Readlink(path string) (string, error)
	Chmod(path string, mode uint32) error
	Truncate(path string, size int64) error
	// Utimes sets a file's times; a nil time is left unchanged.
	Utimes(path string, atime, mtime *time.Time) error
}
