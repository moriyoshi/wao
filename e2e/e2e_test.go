//go:build wao_e2e

package e2e

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var waoBinary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "wao-e2e")
	if err != nil {
		panic(err)
	}
	waoBinary = filepath.Join(dir, "wao")
	out, err := exec.Command("go", "build", "-o", waoBinary, "../cmd/wao").CombinedOutput()
	if err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func runIn(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	out, err := command(dir, env, name, args...)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return out
}

func command(dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func rtDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../rt")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// stressModule creates a consumer module holding the packed guest.
func stressModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	copyTree(t, "testdata/stress", dir)
	mod := fmt.Sprintf("module example.com/waostress\n\ngo 1.24\n\nrequire github.com/moriyoshi/wao/rt v0.0.0\n\nreplace github.com/moriyoshi/wao/rt => %s\n", rtDir(t))
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "guest.wasm"), GuestModule(), 0o644); err != nil {
		t.Fatal(err)
	}
	runIn(t, dir, nil, waoBinary, "pack", "guest.wasm")
	if err := os.Remove(filepath.Join(dir, "guest.wasm")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLinkMatrix(t *testing.T) {
	dir := stressModule(t)
	stress := "WAO_STRESS=" + firstNonEmpty(os.Getenv("WAO_STRESS"), "20s")
	for _, mode := range []struct {
		name  string
		env   []string
		flags []string
	}{
		{"internal", []string{"CGO_ENABLED=0"}, nil},
		{"pie", []string{"CGO_ENABLED=0"}, []string{"-buildmode=pie"}},
		{"external", []string{"CGO_ENABLED=1"}, []string{"-ldflags=-linkmode=external"}},
		{"cgo", []string{"CGO_ENABLED=1"}, []string{"-tags=wao_cgo"}},
		{"gogc1", []string{"CGO_ENABLED=0", "GOGC=1"}, nil},
		{"race", []string{"CGO_ENABLED=1"}, []string{"-race"}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			args := append([]string{"test", "-count=1", "-v", "-timeout=10m"}, mode.flags...)
			args = append(args, "./...")
			out, err := command(dir, append(mode.env, stress), waoBinary, args...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, "calls=") || strings.Contains(line, "worst GC") {
					t.Log(strings.TrimSpace(line))
				}
			}
		})
	}
}

// writeZip stores a module zip; entries are named module@version/path.
func writeZip(t *testing.T, path, prefix string, files map[string][]byte) {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for name, data := range files {
		w, err := archive.Create(prefix + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(data)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buffer.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// publish adds a module version to a file-based GOPROXY tree.
func publish(t *testing.T, proxy, module, version string, files map[string][]byte) {
	t.Helper()
	dir := filepath.Join(proxy, filepath.FromSlash(module), "@v")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	info, _ := json.Marshal(map[string]string{"Version": version, "Time": "2026-01-01T00:00:00Z"})
	for name, data := range map[string][]byte{"list": []byte(version + "\n"), version + ".info": info, version + ".mod": files["go.mod"]} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeZip(t, filepath.Join(dir, version+".zip"), module+"@"+version, files)
}

func readTree(t *testing.T, root string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		data, err := os.ReadFile(path)
		files[filepath.ToSlash(rel)] = data
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

const libSource = `package guestlib

import (
	"errors"

	"github.com/moriyoshi/wao/rt"
)

type noImports struct{}

func (noImports) Func(_, name string) (rt.FuncImport, bool) {
	sig := rt.Sig{Params: []byte{rt.I64}, Results: []byte{rt.I64}}
	if name == "boom" {
		sig = rt.Sig{}
	}
	if name == "doublef" {
		sig = rt.Sig{Params: []byte{rt.F64}, Results: []byte{rt.F64}}
	}
	return rt.FuncImport{Sig: sig, Func: func(_, _ []uint64) error { return errors.New("not provided") }}, true
}
func (noImports) Memory(_, _ string) (*rt.Memory, bool) { return nil, false }
func (noImports) Table(_, _ string) (*rt.Table, bool)   { return nil, false }
func (noImports) Global(_, _ string) (*rt.Global, bool) { return nil, false }

// atInit shows whether a package-level initializer can reach the module.
var atInit, atInitErr = Add(1, 2)

// AtInit returns the result computed during package initialization.
func AtInit() (uint64, error) { return atInit, atInitErr }

// Add adds through the compiled guest.
func Add(a, b uint64) (uint64, error) {
	store, err := rt.NewStore(1 << 20)
	if err != nil {
		return 0, err
	}
	defer store.Close()
	in, err := instantiateGuest(store, noImports{})
	if err != nil {
		return 0, err
	}
	out, err := in.Invoke("add", []uint64{a, b})
	if err != nil {
		return 0, err
	}
	return out[0], nil
}
`

const appSource = `package main

import (
	"errors"
	"fmt"

	"example.com/guestlib"
	"github.com/moriyoshi/wao/rt"
)

func main() {
	sum, err := guestlib.Add(20, 22)
	if errors.Is(err, rt.ErrNotCompiled) {
		fmt.Println("not compiled")
		return
	}
	if err != nil {
		panic(err)
	}
	early, err := guestlib.AtInit()
	if err != nil {
		panic(err)
	}
	fmt.Println("sum:", sum, "init:", early)
}
`

// TestGoGet publishes a package holding a packed module through a real module
// proxy, fetches it into a read-only module cache, and builds a program with
// and without wao.
func TestGoGet(t *testing.T) {
	work := t.TempDir()
	proxy := filepath.Join(work, "proxy")
	cache := filepath.Join(work, "modcache")
	env := []string{"GOPROXY=file://" + proxy, "GOSUMDB=off", "GOMODCACHE=" + cache, "GOFLAGS=", "GOWORK=off", "CGO_ENABLED=0"}
	t.Cleanup(func() { command(work, env, "go", "clean", "-modcache") })

	rtFiles := readTree(t, rtDir(t))
	publish(t, proxy, "github.com/moriyoshi/wao/rt", "v0.1.0", rtFiles)

	lib := filepath.Join(work, "lib")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"go.mod":     []byte("module example.com/guestlib\n\ngo 1.24\n\nrequire github.com/moriyoshi/wao/rt v0.1.0\n"),
		"lib.go":     []byte(libSource),
		"guest.wasm": GuestModule(),
	} {
		if err := os.WriteFile(filepath.Join(lib, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runIn(t, lib, nil, waoBinary, "pack", "guest.wasm")
	if err := os.Remove(filepath.Join(lib, "guest.wasm")); err != nil {
		t.Fatal(err)
	}
	publish(t, proxy, "example.com/guestlib", "v1.0.0", readTree(t, lib))

	app := filepath.Join(work, "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "go.mod"), []byte("module example.com/app\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "main.go"), []byte(appSource), 0o644); err != nil {
		t.Fatal(err)
	}
	runIn(t, app, env, "go", "get", "example.com/guestlib@v1.0.0")
	runIn(t, app, env, "go", "mod", "tidy")

	packed := filepath.Join(cache, "example.com", "guestlib@v1.0.0", "guest_wasip1_armbe.syso")
	info, err := os.Stat(packed)
	if err != nil {
		t.Fatalf("container not in module cache: %v", err)
	}
	if info.Mode().Perm()&0o222 != 0 {
		t.Errorf("module cache file is writable: %v", info.Mode())
	}

	if got := strings.TrimSpace(runIn(t, app, env, "go", "run", ".")); got != "not compiled" {
		t.Errorf("plain go run = %q", got)
	}
	before, _ := os.ReadFile(filepath.Join(app, "go.mod"))
	runIn(t, app, env, waoBinary, "build", "-o", "app.bin", ".")
	if got := strings.TrimSpace(runIn(t, app, env, filepath.Join(app, "app.bin"))); got != "sum: 42 init: 3" {
		t.Errorf("wao build program printed %q", got)
	}
	after, _ := os.ReadFile(filepath.Join(app, "go.mod"))
	if !bytes.Equal(before, after) {
		t.Errorf("wao build changed go.mod:\n%s", after)
	}
	if got := strings.TrimSpace(runIn(t, app, env, waoBinary, "run", ".")); got != "sum: 42 init: 3" {
		t.Errorf("wao run = %q", got)
	}
	if got := strings.TrimSpace(runIn(t, app, env, "go", "run", ".")); got != "not compiled" {
		t.Errorf("plain go run after wao build = %q", got)
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
