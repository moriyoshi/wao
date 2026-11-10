//go:build wao_e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestPGlite compiles PGlite's postgres and initdb with wao and runs a
// single-user session. The assets are not in the repository: point
// WAO_PGLITE_ASSETS at a directory holding pglite.wasm, initdb.wasm,
// pglite.data and pglite.manifest.json from PGlite 0.5.
func TestPGlite(t *testing.T) {
	assets := os.Getenv("WAO_PGLITE_ASSETS")
	if assets == "" {
		t.Skip("WAO_PGLITE_ASSETS not set")
	}
	dir := t.TempDir()
	copyTree(t, "testdata/pglite", dir)
	mod := fmt.Sprintf("module example.com/pglitetest\n\ngo 1.24\n\nrequire github.com/moriyoshi/wao/rt v0.0.0\n\nreplace github.com/moriyoshi/wao/rt => %s\n", rtDir(t))
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pglite", "initdb"} {
		data, err := os.ReadFile(filepath.Join(assets, name+".wasm"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".wasm"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		runIn(t, dir, nil, waoBinary, "pack", "-pkg", "pglitetest", name+".wasm")
		os.Remove(filepath.Join(dir, name+".wasm"))
	}
	runIn(t, dir, []string{"CGO_ENABLED=0"}, waoBinary, "test", "-count=1", "-timeout=10m", ".")
}
