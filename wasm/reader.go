package wasm

import (
	"fmt"
	"unicode/utf8"
)

// Error reports a malformed or invalid module.
type Error struct {
	Offset int
	Msg    string
}

func (e *Error) Error() string { return fmt.Sprintf("wasm: offset %#x: %s", e.Offset, e.Msg) }

// UnsupportedError reports a recognised feature wao does not compile yet.
type UnsupportedError struct {
	Offset  int
	Feature string
}

func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("wasm: offset %#x: unsupported feature: %s", e.Offset, e.Feature)
}

// reader has a sticky error: after a failure every read returns zero and the
// position sits at the end, so decoding loops also stop on r.err.
type reader struct {
	b   []byte
	p   int
	err error
}

func (r *reader) setErr(err error) {
	if r.err == nil {
		r.err = err
	}
	r.p = len(r.b)
}

func (r *reader) fail(format string, args ...any) {
	r.setErr(&Error{Offset: r.p, Msg: fmt.Sprintf(format, args...)})
}

func (r *reader) unsupported(feature string) {
	r.setErr(&UnsupportedError{Offset: r.p, Feature: feature})
}

func (r *reader) remaining() int { return len(r.b) - r.p }

func (r *reader) byte() byte {
	if r.p >= len(r.b) {
		r.fail("unexpected end")
		return 0
	}
	c := r.b[r.p]
	r.p++
	return c
}

func (r *reader) bytes(n int) []byte {
	if n < 0 || n > r.remaining() {
		r.fail("unexpected end")
		return nil
	}
	s := r.b[r.p : r.p+n : r.p+n]
	r.p += n
	return s
}

func (r *reader) uleb(bits uint) uint64 {
	var v uint64
	var shift uint
	for {
		c := r.byte()
		if r.err != nil {
			return 0
		}
		v |= uint64(c&0x7f) << shift
		shift += 7
		if c&0x80 == 0 {
			if shift > bits && (c&0x7f)>>(bits-(shift-7)) != 0 {
				r.fail("integer too large")
				return 0
			}
			return v
		}
		if shift >= bits {
			r.fail("integer representation too long")
			return 0
		}
	}
}

func (r *reader) sleb(bits uint) int64 {
	var v int64
	var shift uint
	for {
		c := r.byte()
		if r.err != nil {
			return 0
		}
		v |= int64(c&0x7f) << shift
		shift += 7
		if c&0x80 == 0 {
			if shift > bits {
				// The sign bit and the unused bits above it must agree.
				used := bits - (shift - 7)
				if top := (c & 0x7f) >> (used - 1); top != 0 && top != 0x7f>>(used-1) {
					r.fail("integer too large")
					return 0
				}
			}
			if shift < 64 && c&0x40 != 0 {
				v |= -1 << shift
			}
			return v
		}
		if shift >= bits {
			r.fail("integer representation too long")
			return 0
		}
	}
}

func (r *reader) u32() uint32 { return uint32(r.uleb(32)) }

// count reads a vector length. Every element takes at least one byte, so a
// larger count cannot be satisfied and must not drive an allocation.
func (r *reader) count() int {
	n := r.u32()
	if uint64(n) > uint64(r.remaining()) {
		r.fail("vector length exceeds input")
		return 0
	}
	return int(n)
}

func (r *reader) name() string {
	n := r.u32()
	if uint64(n) > uint64(r.remaining()) {
		r.fail("unexpected end")
		return ""
	}
	s := r.bytes(int(n))
	if !utf8.Valid(s) {
		r.fail("malformed UTF-8")
		return ""
	}
	return string(s)
}
