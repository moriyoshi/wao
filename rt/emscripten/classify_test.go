package emscripten

import (
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wao/rt"
)

func funcImport(module, name, sig string) ImportInfo {
	return ImportInfo{Module: module, Name: name, Sig: parseSig(sig)}
}

func TestBuiltinSignaturesParse(t *testing.T) {
	for name, b := range builtins {
		if sig := parseSig(b.sig); len(sig.Results) > 1 {
			t.Errorf("%s: more than one result", name)
		}
		if b.older != "" {
			parseSig(b.older)
		}
	}
}

func TestClassify(t *testing.T) {
	c, err := Classify(&ModuleInfo{
		Exports: []string{"__wasm_call_ctors"},
		Imports: []ImportInfo{
			funcImport(moduleWASI, "fd_write", "iippp"),
			funcImport(moduleEnv, "my_function", "ii"),
			{Module: moduleEnv, Name: "memory", Kind: ImportMemory},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Emscripten || len(c.Provided) != 2 || len(c.Host) != 1 || c.Host[0].Name != "my_function" {
		t.Errorf("%+v", c)
	}
}

func TestClassifyOtherModules(t *testing.T) {
	c, err := Classify(&ModuleInfo{Imports: []ImportInfo{funcImport("host", "log", "vi")}, Exports: []string{"add"}})
	if err != nil {
		t.Fatal(err)
	}
	if c.Emscripten {
		t.Error("a module without Emscripten markers was classified as Emscripten")
	}
}

func TestClassifyMinified(t *testing.T) {
	_, err := Classify(&ModuleInfo{Imports: []ImportInfo{funcImport("a", "b", "v"), funcImport("a", "aa", "i")}})
	if !errors.Is(err, ErrMinified) {
		t.Errorf("err = %v", err)
	}
	// A readable name means the module was not minified, whatever its module.
	if _, err := Classify(&ModuleInfo{Imports: []ImportInfo{funcImport("a", "readable_name", "v")}}); err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestClassifyRejections(t *testing.T) {
	for name, want := range map[string]string{
		"emscripten_asm_const_int":  "EM_ASM",
		"emscripten_run_script_int": "emscripten_run_script",
		"_embind_register_class":    "Embind",
		"invoke_vxi":                "signature",
	} {
		_, err := Classify(&ModuleInfo{Exports: []string{"__wasm_call_ctors"}, Imports: []ImportInfo{funcImport(moduleEnv, name, "v")}})
		var imp *ImportError
		if !errors.As(err, &imp) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestClassifyReportsEveryProblem(t *testing.T) {
	_, err := Classify(&ModuleInfo{Exports: []string{"__wasm_call_ctors"}, Imports: []ImportInfo{
		funcImport(moduleEnv, "emscripten_asm_const_int", "v"),
		funcImport(moduleEnv, "invoke_v", "v"),
		{Module: moduleEnv, Name: "__memory_base", Kind: ImportGlobal},
	}})
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"emscripten_asm_const_int", "invoke_v", "__memory_base"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not mention %s", err, want)
		}
	}
}

func TestClassifySignatureMismatch(t *testing.T) {
	_, err := Classify(&ModuleInfo{Exports: []string{"__wasm_call_ctors"}, Imports: []ImportInfo{
		{Module: moduleWASI, Name: "fd_seek", Sig: rt.Sig{Params: []byte{rt.I32, rt.I32, rt.I32, rt.I32, rt.I32}, Results: []byte{rt.I32}}},
	}})
	if err == nil || !strings.Contains(err.Error(), "WASM_BIGINT") {
		t.Errorf("err = %v", err)
	}
}

func TestClassifyExceptionsAndLongjmp(t *testing.T) {
	c, err := Classify(&ModuleInfo{Exports: []string{"__wasm_call_ctors"}, Imports: []ImportInfo{
		funcImport(moduleEnv, "invoke_vii", "viii"),
		funcImport(moduleEnv, "invoke_jiiij", "jiiiij"),
		funcImport(moduleEnv, "invoke_v", "vi"),
		funcImport(moduleEnv, "_emscripten_throw_longjmp", "v"),
		funcImport(moduleEnv, "__cxa_find_matching_catch_4", "ppp"),
		funcImport(moduleEnv, "__cxa_begin_catch", "pp"),
		// Emscripten 3.1's localtime returned nothing.
		funcImport(moduleEnv, "_localtime_js", "vjp"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Host) != 0 || len(c.Provided) != 7 {
		t.Errorf("%+v", c)
	}
	// The wrapper's own type must follow from its name.
	if _, err := Classify(&ModuleInfo{Exports: []string{"__wasm_call_ctors"}, Imports: []ImportInfo{funcImport(moduleEnv, "invoke_vii", "vii")}}); err == nil {
		t.Error("invoke_vii without the index parameter was accepted")
	}
}

func global(module, name string, mutable bool) ImportInfo {
	return ImportInfo{Module: module, Name: name, Kind: ImportGlobal, Global: rt.I32, Mutable: mutable}
}

func TestClassifyDylink(t *testing.T) {
	imports := []ImportInfo{
		global(moduleEnv, "__memory_base", false),
		global(moduleEnv, "__table_base", false),
		global(moduleEnv, "__stack_pointer", true),
		global(gotMem, "__heap_base", true),
		global(gotFunc, "callback", true),
		{Module: moduleEnv, Name: "memory", Kind: ImportMemory},
		{Module: moduleEnv, Name: "__indirect_function_table", Kind: ImportTable},
	}
	c, err := Classify(&ModuleInfo{Exports: []string{"__wasm_call_ctors"}, Imports: imports, Dylink: &DylinkInfo{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Provided) != len(imports) {
		t.Errorf("%+v", c)
	}
	if _, err := Classify(&ModuleInfo{Exports: []string{"__wasm_call_ctors"}, Imports: imports}); err == nil || !strings.Contains(err.Error(), "dylink.0") {
		t.Errorf("globals without dylink.0: err = %v", err)
	}
	bad := []ImportInfo{global(moduleEnv, "__memory_base", true), global(moduleEnv, "other", false)}
	_, err = Classify(&ModuleInfo{Exports: []string{"__wasm_call_ctors"}, Imports: bad, Dylink: &DylinkInfo{}})
	if err == nil || !strings.Contains(err.Error(), "__memory_base") || !strings.Contains(err.Error(), "other") {
		t.Errorf("err = %v", err)
	}
	_, err = Classify(&ModuleInfo{Exports: []string{"__wasm_call_ctors"}, Dylink: &DylinkInfo{Needed: []string{"libfoo.so"}}})
	if err == nil || !strings.Contains(err.Error(), "libfoo.so") {
		t.Errorf("needed: err = %v", err)
	}
}

func TestParseDylink(t *testing.T) {
	// MEM_INFO (size 300, align 2^4, table 7, align 0), then NEEDED ["a.so"],
	// then an unknown subsection.
	data := []byte{1, 5, 0xac, 0x02, 4, 7, 0, 2, 6, 1, 4, 'a', '.', 's', 'o', 9, 1, 0}
	info, err := ParseDylink(data)
	if err != nil {
		t.Fatal(err)
	}
	if info.MemorySize != 300 || info.MemoryAlign != 4 || info.TableSize != 7 || len(info.Needed) != 1 || info.Needed[0] != "a.so" {
		t.Errorf("%+v", info)
	}
	for n := 1; n < len(data); n++ {
		if n == 7 || n == 15 {
			continue // a whole number of subsections
		}
		if _, err := ParseDylink(data[:n]); err == nil {
			t.Errorf("truncation to %d bytes was accepted", n)
		}
	}
}
