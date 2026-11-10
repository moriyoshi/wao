package emscripten

import (
	"bytes"
	"testing"
)

func wantErrno(t *testing.T, err error, want Errno) {
	t.Helper()
	if err != want {
		t.Errorf("err = %v, want %v", err, want)
	}
}

func TestMemFSFiles(t *testing.T) {
	fs := NewMemFS()
	if err := fs.WriteFile("/a/b/c.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	data, err := fs.ReadFile("/a/b/c.txt")
	if err != nil || string(data) != "hello" {
		t.Fatalf("%q, %v", data, err)
	}
	_, err = fs.Open("/a/b/c.txt", OpenWrite|OpenCreate|OpenExclusive, 0o644)
	wantErrno(t, err, EEXIST)
	_, err = fs.Open("/missing", OpenRead, 0)
	wantErrno(t, err, ENOENT)
	_, err = fs.Open("/a/b", OpenWrite, 0)
	wantErrno(t, err, EISDIR)
	_, err = fs.Open("/a/b/c.txt/d", OpenRead, 0)
	wantErrno(t, err, ENOTDIR)
	_, err = fs.Open("/a/b/c.txt", OpenRead|OpenDirectory, 0)
	wantErrno(t, err, ENOTDIR)

	f, err := fs.Open("/a/b/c.txt", OpenReadWrite|OpenTruncate, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("xy"), 3); err != nil {
		t.Fatal(err)
	}
	data, _ = fs.ReadFile("/a/b/c.txt")
	if !bytes.Equal(data, []byte("\x00\x00\x00xy")) {
		t.Errorf("sparse write: %q", data)
	}
	if err := f.Truncate(1); err != nil {
		t.Fatal(err)
	}
	if st, _ := f.Stat(); st.Size != 1 {
		t.Errorf("size %d", st.Size)
	}
}

func TestMemFSDirectories(t *testing.T) {
	fs := NewMemFS()
	if err := fs.Mkdir("/d", 0o755); err != nil {
		t.Fatal(err)
	}
	wantErrno(t, fs.Mkdir("/d", 0o755), EEXIST)
	wantErrno(t, fs.Mkdir("/no/such", 0o755), ENOENT)
	fs.WriteFile("/d/z", nil)
	fs.WriteFile("/d/a", nil)
	wantErrno(t, fs.Rmdir("/d"), ENOTEMPTY)
	wantErrno(t, fs.Unlink("/d"), EISDIR)
	wantErrno(t, fs.Rmdir("/d/a"), ENOTDIR)
	entries, err := fs.ReadDir("/d")
	if err != nil || len(entries) != 2 || entries[0].Name != "z" || entries[1].Name != "a" {
		t.Errorf("creation order not kept: %v %v", entries, err)
	}
	if err := fs.Unlink("/d/z"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unlink("/d/a"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Rmdir("/d"); err != nil {
		t.Fatal(err)
	}
	wantErrno(t, fs.Rmdir("/"), EINVAL)
}

func TestMemFSRename(t *testing.T) {
	fs := NewMemFS()
	fs.WriteFile("/x/a", []byte("a"))
	fs.WriteFile("/x/b", []byte("b"))
	if err := fs.Rename("/x/a", "/x/b"); err != nil {
		t.Fatal(err)
	}
	data, _ := fs.ReadFile("/x/b")
	if string(data) != "a" {
		t.Errorf("rename over a file left %q", data)
	}
	_, err := fs.Stat("/x/a")
	wantErrno(t, err, ENOENT)
	fs.Mkdir("/x/sub", 0o755)
	wantErrno(t, fs.Rename("/x", "/x/sub/inside"), EINVAL)
	wantErrno(t, fs.Rename("/x/b", "/x/sub"), EISDIR)
	if err := fs.Rename("/x/b", "/x/b"); err != nil {
		t.Errorf("rename onto itself: %v", err)
	}
}

func TestMemFSSymlinks(t *testing.T) {
	fs := NewMemFS()
	fs.WriteFile("/real/f", []byte("data"))
	if err := fs.Symlink("real", "/rel"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Symlink("/real/f", "/abs"); err != nil {
		t.Fatal(err)
	}
	data, err := fs.ReadFile("/rel/f")
	if err != nil || string(data) != "data" {
		t.Errorf("through relative link: %q, %v", data, err)
	}
	st, err := fs.Stat("/abs")
	if err != nil || st.Mode&ModeType != ModeRegular {
		t.Errorf("stat: %+v %v", st, err)
	}
	st, err = fs.Lstat("/abs")
	if err != nil || st.Mode&ModeType != ModeSymlink {
		t.Errorf("lstat: %+v %v", st, err)
	}
	target, err := fs.Readlink("/abs")
	if err != nil || target != "/real/f" {
		t.Errorf("readlink: %q %v", target, err)
	}
	_, err = fs.Readlink("/real/f")
	wantErrno(t, err, EINVAL)
	fs.Symlink("/loop2", "/loop1")
	fs.Symlink("/loop1", "/loop2")
	_, err = fs.Stat("/loop1")
	wantErrno(t, err, ELOOP)
	if _, err := fs.Open("/abs", OpenRead|OpenNoFollow, 0); err != ELOOP {
		t.Errorf("O_NOFOLLOW: %v", err)
	}
}

func TestMemFSPermissions(t *testing.T) {
	fs := NewMemFS()
	fs.WriteFile("/r", []byte("x"))
	if err := fs.Chmod("/r", 0o444); err != nil {
		t.Fatal(err)
	}
	_, err := fs.Open("/r", OpenWrite, 0)
	wantErrno(t, err, EACCES)
	if _, err := fs.Open("/r", OpenRead, 0); err != nil {
		t.Errorf("read-only open: %v", err)
	}
	wantErrno(t, fs.Truncate("/r", 0), EACCES)
}

func TestMemFSDevices(t *testing.T) {
	fs := NewMemFS()
	null, err := fs.Open("/dev/null", OpenReadWrite, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := null.WriteAt([]byte("gone"), 0); n != 4 || err != nil {
		t.Errorf("write: %d %v", n, err)
	}
	if n, _ := null.ReadAt(make([]byte, 8), 0); n != 0 {
		t.Errorf("read %d bytes from null", n)
	}
	random, err := fs.Open("/dev/urandom", OpenRead, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 32)
	if n, _ := random.ReadAt(buf, 0); n != 32 || bytes.Equal(buf, make([]byte, 32)) {
		t.Errorf("urandom: %d %x", n, buf)
	}
}

func TestMemFSLimit(t *testing.T) {
	fs := NewMemFS()
	fs.Limit = 100
	f, err := fs.Open("/f", OpenReadWrite|OpenCreate, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	wantErrno(t, f.Truncate(1<<62), ENOSPC)
	_, err = f.WriteAt([]byte("x"), 1<<62)
	wantErrno(t, err, ENOSPC)
	if err := f.Truncate(100); err != nil {
		t.Fatal(err)
	}
	wantErrno(t, f.Truncate(101), ENOSPC)
	if err := fs.Unlink("/f"); err != nil {
		t.Fatal(err)
	}
	if err := fs.WriteFile("/g", make([]byte, 100)); err != nil {
		t.Errorf("space was not returned by unlink: %v", err)
	}
}
