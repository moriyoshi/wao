//go:build linux

package rt

import (
	"math"
	"syscall"
)

// reserve maps n bytes of inaccessible address space for a linear memory.
//
// It asks for transparent huge pages, which the kernel only backs whole 2 MiB
// ranges of committed memory with, so a memory never holds more than it has
// committed. SQLite's page cache made nearly 12 million dTLB misses a run
// without them and ran 0.9% slower. The advice fails harmlessly where THP is
// off.
func reserve(n uint64) ([]byte, error) {
	if n > math.MaxInt {
		return nil, ErrUnsupportedPlatform
	}
	b, err := syscall.Mmap(-1, 0, int(n), syscall.PROT_NONE, syscall.MAP_ANON|syscall.MAP_PRIVATE|syscall.MAP_NORESERVE)
	if err != nil {
		return nil, err
	}
	syscall.Madvise(b, syscall.MADV_HUGEPAGE)
	return b, nil
}

// mapStack maps n bytes of readable and writable memory.
func mapStack(n int) ([]byte, error) {
	return syscall.Mmap(-1, 0, n, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE|syscall.MAP_NORESERVE)
}

func commit(b []byte) error { return syscall.Mprotect(b, syscall.PROT_READ|syscall.PROT_WRITE) }

func protectNone(b []byte) error { return syscall.Mprotect(b, syscall.PROT_NONE) }

func unmap(b []byte) error { return syscall.Munmap(b) }
