//go:build wao_e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// emscriptenTree writes the test program shared by both ways of building
// guests, plus the tests specific to one of them.
func emscriptenTree(t *testing.T, dir, extra string) {
	t.Helper()
	copyTree(t, "testdata/emscripten/app", dir)
	copyTree(t, extra, dir)
	copyTree(t, "testdata/emscripten/expected", filepath.Join(dir, "expected"))
	mod := fmt.Sprintf("module example.com/emtest\n\ngo 1.24\n\nrequire github.com/moriyoshi/wao/rt v0.0.0\n\nreplace github.com/moriyoshi/wao/rt => %s\n", rtDir(t))
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o644); err != nil {
		t.Fatal(err)
	}
}

// emscriptenModule creates a consumer module holding the packed Emscripten
// guests and the output they must produce.
func emscriptenModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	emscriptenTree(t, dir, "testdata/emscripten/app-emcc")
	for _, name := range []string{"hello", "hello_o0", "hello_start", "hello_imported", "tz", "files", "memtime", "faults", "hostcall", "cxx", "sql", "sjlj", "eh", "dylink", "dylink_pic", "simd", "sql_simd"} {
		data, err := os.ReadFile(filepath.Join("testdata/emscripten/guests", name+".wasm"))
		if err != nil {
			t.Fatal(err)
		}
		input := filepath.Join(dir, name+".wasm")
		if err := os.WriteFile(input, data, 0o644); err != nil {
			t.Fatal(err)
		}
		runIn(t, dir, nil, waoBinary, "pack", name+".wasm")
		if err := os.Remove(input); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestEmscripten(t *testing.T) { runEmscriptenSuite(t, emscriptenModule(t)) }

func fixture(t *testing.T, parts ...string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join(append([]string{"testdata/emscripten"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func libraries(t *testing.T, names ...string) []string {
	t.Helper()
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = fixture(t, "lib", name+".a")
	}
	return paths
}

// linkObjects packs the listed objects and libraries as one guest.
func linkObjects(t *testing.T, dir, base string, objects []string, flags []string, libs ...string) {
	t.Helper()
	args := append([]string{"pack", "-o", base + "_wasip1_armbe.syso", "-pkg", "emtest"}, flags...)
	for _, object := range objects {
		args = append(args, fixture(t, "objects", object+".o"))
	}
	runIn(t, dir, nil, waoBinary, append(args, libs...)...)
}

// TestEmscriptenLinked builds the programs TestEmscripten runs from relocatable
// objects, linked by wao pack instead of wasm-ld, and holds them to the same
// expected output.
func TestEmscriptenLinked(t *testing.T) {
	dir := t.TempDir()
	emscriptenTree(t, dir, "testdata/emscripten/app-linked")
	c := libraries(t, "libstubs", "libc", "libdlmalloc", "libemcc", "libbuiltins")
	cxx := append(libraries(t, "libc++-noexcept", "libc++abi-noexcept"), c...)
	for _, name := range []string{"hello", "files", "memtime", "faults", "hostcall", "tz"} {
		linkObjects(t, dir, name, []string{name}, nil, c...)
	}
	linkObjects(t, dir, "cxx", []string{"cxx"}, nil, cxx...)
	linkObjects(t, dir, "sql", []string{"sql", "sqlite3"}, nil, c...)
	linkObjects(t, dir, "sjlj", []string{"sjlj"}, nil, c...)
	linkObjects(t, dir, "eh", []string{"eh"}, nil, append(libraries(t, "libc++-except", "libc++abi-except"), c...)...)
	multi := []string{"multi_a", "multi_b", "multi_cc1", "multi_cc2"}
	linkObjects(t, dir, "multi", multi, []string{"-export", "multi_exported"}, append(libraries(t, "libextra"), cxx...)...)
	runEmscriptenSuite(t, dir)
}

// TestLinkErrors checks that problems surface when a module is packed.
func TestLinkErrors(t *testing.T) {
	c := libraries(t, "libstubs", "libc", "libdlmalloc", "libemcc", "libbuiltins")
	for name, tc := range map[string]struct {
		objects []string
		flags   []string
		want    string
	}{
		"undefined data": {[]string{"undef_data"}, nil, "undefined data symbol missing_variable"},
		"signature":      {[]string{"sig_a", "sig_b"}, nil, "function signature mismatch for conflicted"},
		"duplicate":      {[]string{"dup_a", "dup_b"}, nil, "duplicate symbol duplicated"},
		"missing export": {[]string{"hello"}, []string{"-export", "no_such_function"}, "no_such_function is not defined"},
		"EM_ASM":         {[]string{"emasm"}, nil, "EM_ASM"},
		"EM_JS":          {[]string{"emjs"}, nil, "EM_JS"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			args := append([]string{"pack", "-o", "m_wasip1_armbe.syso", "-pkg", "x"}, tc.flags...)
			for _, object := range tc.objects {
				args = append(args, fixture(t, "objects", object+".o"))
			}
			out, err := command(dir, nil, waoBinary, append(args, c...)...)
			if err == nil || !strings.Contains(out, tc.want) {
				t.Errorf("err = %v, out = %s", err, out)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "m_wasip1_armbe.syso")); statErr == nil {
				t.Error("a container was written for a failed link")
			}
		})
	}
}

func runEmscriptenSuite(t *testing.T, dir string) {
	if out := runIn(t, dir, []string{"WAO_PLAIN=1"}, "go", "test", "-count=1", "-run=TestNotCompiled", "."); !strings.Contains(out, "ok") {
		t.Errorf("plain go test: %s", out)
	}
	for _, mode := range []struct {
		name  string
		env   []string
		flags []string
	}{
		{"internal", []string{"CGO_ENABLED=0"}, nil},
		{"external", []string{"CGO_ENABLED=1"}, []string{"-ldflags=-linkmode=external"}},
		{"race", []string{"CGO_ENABLED=1"}, []string{"-race"}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			args := append([]string{"test", "-count=1", "-timeout=5m"}, mode.flags...)
			out, err := command(dir, mode.env, waoBinary, append(args, ".")...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}

// TestRejectedModules checks that modules wao cannot serve fail at pack time.
func TestRejectedModules(t *testing.T) {
	for name, want := range map[string]string{"minified": "minified", "emasm": "EM_ASM", "eh_wasm": "exception handling"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			data, err := os.ReadFile(filepath.Join("testdata/emscripten/guests", name+".wasm"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "m.wasm"), data, 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := command(dir, nil, waoBinary, "pack", "m.wasm")
			if err == nil || !strings.Contains(out, want) {
				t.Errorf("err = %v, out = %s", err, out)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "m_wasip1_armbe.syso")); statErr == nil {
				t.Error("a container was written for a rejected module")
			}
		})
	}
}
