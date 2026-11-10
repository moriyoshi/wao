//go:build wao_e2e

package e2e

import (
	"os"
	"os/exec"
	"runtime"
	"testing"
)

// TestEmscriptenAmd64 runs the Emscripten suite on linux/amd64 from another
// architecture: the host's wao cross-compiles the modules, and the test
// binaries run under qemu-x86_64. WAO_AMD64_ROOT names an x86-64 root
// filesystem for qemu's -L, which the binaries' dynamic loader comes from.
func TestEmscriptenAmd64(t *testing.T) {
	root := os.Getenv("WAO_AMD64_ROOT")
	if root == "" || runtime.GOARCH == "amd64" {
		t.Skip("WAO_AMD64_ROOT not set, or already on amd64")
	}
	qemu, err := exec.LookPath("qemu-x86_64")
	if err != nil {
		t.Skip("qemu-x86_64 not found")
	}
	dir := emscriptenModule(t)
	runner := qemu + " -L " + root
	env := []string{"GOARCH=amd64", "CGO_ENABLED=0"}
	t.Log(runIn(t, dir, env, waoBinary, "test", "-exec", runner, "-count=1", "-timeout=10m", "-v", "."))
	runIn(t, dir, append(env, "WAO_PLAIN=1"), "go", "test", "-exec", runner, "-count=1", "-run=TestNotCompiled", ".")
}
