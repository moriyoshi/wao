package wasm

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const header = "\x00asm\x01\x00\x00\x00"

// funcBody builds a module with one function of type [] -> [], with body bytes
// following an empty locals declaration.
func funcBody(body string) []byte {
	code := "\x00" + body
	entry := string(rune(len(code))) + code
	section := "\x01" + entry
	return []byte(header +
		"\x01\x04\x01\x60\x00\x00" + // type section
		"\x03\x02\x01\x00" + // function section
		"\x05\x03\x01\x00\x01" + // memory section
		"\x0a" + string(rune(len(section))) + section)
}

func TestUnsupportedFeatures(t *testing.T) {
	for name, tc := range map[string]struct {
		data    []byte
		feature string
	}{
		"atomics":  {funcBody("\xfe\x03\x00\x0b"), "threads (atomics)"},
		"try":      {funcBody("\x06\x40\x0b\x0b"), "exception handling"},
		"tag":      {[]byte(header + "\x0d\x03\x01\x00\x00"), "exception handling (tag section)"},
		"shared":   {[]byte(header + "\x05\x04\x01\x03\x01\x01"), "threads (shared memory)"},
		"memory64": {[]byte(header + "\x05\x03\x01\x04\x01"), "memory64"},
		"call_ref": {funcBody("\x14\x00\x0b"), "typed function references"},
		"relaxed":  {funcBody("\xfd\x80\x02\x0b"), "relaxed SIMD"},
	} {
		err := check(tc.data)
		var unsupported *UnsupportedError
		if !errors.As(err, &unsupported) || unsupported.Feature != tc.feature {
			t.Errorf("%s: err = %v, want unsupported %q", name, err, tc.feature)
		}
	}
}

func TestSmallModules(t *testing.T) {
	if err := check(funcBody("\x0b")); err != nil {
		t.Errorf("empty function: %v", err)
	}
	if err := check(funcBody("\x41\x00\x0b")); err == nil {
		t.Error("value left on the stack was accepted")
	}
	if err := check(funcBody("\x00")); err == nil {
		t.Error("body without end was accepted")
	}
}

func TestRelocatableDetection(t *testing.T) {
	linked, err := Decode([]byte(header))
	if err != nil || linked.IsRelocatable() {
		t.Fatalf("linked = %+v, %v", linked, err)
	}
	object, err := Decode([]byte(header + "\x00\x09\x07linking\x02"))
	if err != nil || !object.IsRelocatable() {
		t.Fatalf("object = %+v, %v", object, err)
	}
}

func FuzzDecodeValidate(f *testing.F) {
	seeds, _ := filepath.Glob("../testdata/spec/v2/[a-f]*.wasm")
	for i, path := range seeds {
		if i%8 != 0 {
			continue
		}
		if data, err := os.ReadFile(path); err == nil {
			f.Add(data)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := Decode(data)
		if err == nil {
			m.Validate()
		}
	})
}
