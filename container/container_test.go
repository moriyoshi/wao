package container

import (
	"bytes"
	"errors"
	"go/build"
	"testing"
)

var module = []byte("\x00asm\x01\x00\x00\x00")

func TestRoundTrip(t *testing.T) {
	for _, m := range [][]byte{module, append(bytes.Clone(module), 0, 3, 'a', 'b', 'c')} {
		got, err := Extract(Pack(m))
		if err != nil || !bytes.Equal(got, m) {
			t.Fatalf("Extract(Pack(%x)) = %x, %v", m, got, err)
		}
	}
	if !bytes.Equal(Pack(module), Pack(module)) {
		t.Fatal("Pack is not deterministic")
	}
}

func TestExtractRejects(t *testing.T) {
	packed := Pack(module)
	native := bytes.Clone(packed)
	native[18] = 183 // EM_AARCH64
	notWasm := bytes.Clone(packed)
	notWasm[64] = 'X'
	for name, data := range map[string][]byte{
		"raw wasm": module, "empty": nil, "truncated": packed[:40], "native object": native, "not wasm": notWasm,
	} {
		if _, err := Extract(data); !errors.Is(err, ErrNotContainer) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// TestSuffixMatchesNoTarget guards the property go-get distribution relies on.
func TestSuffixMatchesNoTarget(t *testing.T) {
	for _, target := range [][2]string{
		{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "arm64"}, {"windows", "amd64"},
		{"js", "wasm"}, {"wasip1", "wasm"}, {"zos", "s390x"}, {"linux", "arm"},
	} {
		c := build.Default
		c.GOOS, c.GOARCH = target[0], target[1]
		if ok, err := c.MatchFile("/nonexistent", "foo"+Suffix); ok || err != nil {
			t.Errorf("%v selected the container: %v, %v", target, ok, err)
		}
	}
}

func FuzzExtract(f *testing.F) {
	f.Add(Pack(module))
	f.Add(module)
	f.Fuzz(func(t *testing.T, data []byte) { Extract(data) })
}
