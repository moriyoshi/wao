package emscripten

import "fmt"

// Errno is an Emscripten error number. Emscripten uses WASI's numbering, not
// Linux's, for both system calls and WASI functions.
type Errno uint32

// Error numbers a filesystem may return.
const (
	EACCES       Errno = 2
	EAGAIN       Errno = 6
	EBADF        Errno = 8
	EEXIST       Errno = 20
	EFAULT       Errno = 21
	EFBIG        Errno = 22
	EINVAL       Errno = 28
	EIO          Errno = 29
	EISDIR       Errno = 31
	ELOOP        Errno = 32
	EMFILE       Errno = 33
	ENAMETOOLONG Errno = 37
	ENODEV       Errno = 43
	ENOENT       Errno = 44
	ENOMEM       Errno = 48
	ENOSPC       Errno = 51
	ENOSYS       Errno = 52
	ENOTDIR      Errno = 54
	ENOTEMPTY    Errno = 55
	ENOTTY       Errno = 59
	EOVERFLOW    Errno = 61
	EPERM        Errno = 63
	EPIPE        Errno = 64
	ERANGE       Errno = 68
	EROFS        Errno = 69
	ESPIPE       Errno = 70
	EXDEV        Errno = 75
	ENOTSUP      Errno = 138
)

func (e Errno) Error() string { return fmt.Sprintf("errno %d", uint32(e)) }

// errnoOf maps a filesystem error to a number; anything unrecognised is EIO.
func errnoOf(err error) Errno {
	if e, ok := err.(Errno); ok {
		return e
	}
	return EIO
}
