package main

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/rt/emscripten"
	"github.com/moriyoshi/wao/wasm"
)

// classify reports who implements a module's imports.
func classify(m *wasm.Module) (*emscripten.Classification, error) {
	info := &emscripten.ModuleInfo{}
	for i := range m.Imports {
		im := &m.Imports[i]
		out := emscripten.ImportInfo{Module: im.Module, Name: im.Name}
		switch im.Kind {
		case wasm.ExternFunc:
			out.Kind = emscripten.ImportFunc
			t := &m.Types[im.Func]
			out.Sig = rt.Sig{Params: valueKinds(t.Params), Results: valueKinds(t.Results)}
		case wasm.ExternTable:
			out.Kind = emscripten.ImportTable
		case wasm.ExternMemory:
			out.Kind = emscripten.ImportMemory
		case wasm.ExternGlobal:
			out.Kind = emscripten.ImportGlobal
			out.Global, out.Mutable = byte(im.Global.Type), im.Global.Mutable
		}
		info.Imports = append(info.Imports, out)
	}
	for i := range m.Exports {
		info.Exports = append(info.Exports, m.Exports[i].Name)
	}
	for i := range m.Custom {
		if m.Custom[i].Name == "dylink.0" {
			dylink, err := emscripten.ParseDylink(m.Custom[i].Data)
			if err != nil {
				return nil, err
			}
			info.Dylink = dylink
		}
	}
	return emscripten.Classify(info)
}

func valueKinds(types []wasm.ValType) []byte {
	kinds := make([]byte, len(types))
	for i, t := range types {
		kinds[i] = byte(t)
	}
	return kinds
}

// methodNames gives each host import a distinct exported Go method name.
func methodNames(host []emscripten.ImportInfo) []string {
	names := make([]string, len(host))
	used := map[string]bool{}
	for i := range host {
		base := methodName(host[i].Name)
		name := base
		for n := 2; used[name]; n++ {
			name = fmt.Sprintf("%s%d", base, n)
		}
		used[name] = true
		names[i] = name
	}
	return names
}

func methodName(s string) string {
	var b strings.Builder
	upper := true
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			upper = true
			continue
		}
		if upper {
			r = unicode.ToUpper(r)
			upper = false
		}
		b.WriteRune(r)
	}
	name := b.String()
	if name == "" || !unicode.IsLetter(rune(name[0])) || !unicode.IsUpper(rune(name[0])) {
		name = "Import" + name
	}
	return name
}

func goType(kind byte) string {
	switch kind {
	case rt.I32:
		return "int32"
	case rt.I64:
		return "int64"
	case rt.F32:
		return "float32"
	}
	return "float64"
}

func kindName(kind byte) string {
	return map[byte]string{rt.I32: "rt.I32", rt.I64: "rt.I64", rt.F32: "rt.F32", rt.F64: "rt.F64"}[kind]
}

func kindList(kinds []byte) string {
	if len(kinds) == 0 {
		return "nil"
	}
	parts := make([]string, len(kinds))
	for i, k := range kinds {
		parts[i] = kindName(k)
	}
	return "[]byte{" + strings.Join(parts, ", ") + "}"
}

func fromBits(kind byte, value string) string {
	switch kind {
	case rt.I32:
		return "int32(" + value + ")"
	case rt.I64:
		return "int64(" + value + ")"
	case rt.F32:
		return "math.Float32frombits(uint32(" + value + "))"
	}
	return "math.Float64frombits(" + value + ")"
}

func toBits(kind byte, value string) string {
	switch kind {
	case rt.I32:
		return "uint64(uint32(" + value + "))"
	case rt.I64:
		return "uint64(" + value + ")"
	case rt.F32:
		return "uint64(math.Float32bits(" + value + "))"
	}
	return "math.Float64bits(" + value + ")"
}

func usesFloat(host []emscripten.ImportInfo) bool {
	for i := range host {
		for _, k := range append(append([]byte(nil), host[i].Sig.Params...), host[i].Sig.Results...) {
			if k == rt.F32 || k == rt.F64 {
				return true
			}
		}
	}
	return false
}

// emscriptenBinding generates the instantiation function for an Emscripten
// module. Imports the runtime does not provide become methods of an interface,
// so a missing implementation is a Go compile error.
func emscriptenBinding(pkg, base, packed, id string, host []emscripten.ImportInfo) string {
	var b strings.Builder
	name := exported(base)
	iface := strings.ToLower(name[:1]) + name[1:] + "Host"
	methods := methodNames(host)

	fmt.Fprintf(&b, "%s\n\npackage %s\n\nimport (\n", stubHeader, pkg)
	if usesFloat(host) {
		b.WriteString("\t\"math\"\n\n")
	}
	b.WriteString("\t\"github.com/moriyoshi/wao/rt\"\n\t\"github.com/moriyoshi/wao/rt/emscripten\"\n)\n\n")

	if len(host) != 0 {
		fmt.Fprintf(&b, "// %s declares the imports of the module packed in %s that the\n// wao runtime does not provide. Returning an error abandons the guest call.\ntype %s interface {\n", iface, packed, iface)
		for i := range host {
			sig := &host[i].Sig
			params := []string{"m *emscripten.Module"}
			for k, kind := range sig.Params {
				params = append(params, fmt.Sprintf("a%d %s", k, goType(kind)))
			}
			var results []string
			for _, kind := range sig.Results {
				results = append(results, goType(kind))
			}
			results = append(results, "error")
			fmt.Fprintf(&b, "\t// %s implements %s.%s.\n\t%s(%s) (%s)\n", methods[i], host[i].Module, host[i].Name, methods[i], strings.Join(params, ", "), strings.Join(results, ", "))
		}
		b.WriteString("}\n\n")
	}

	hostParam, hostList := "", "nil"
	if len(host) != 0 {
		hostParam = ", host " + iface
		hostList = "hosts"
	}
	fmt.Fprintf(&b, "// instantiate%s creates an instance of the module packed in %s and runs\n// its constructors. It returns rt.ErrNotCompiled unless the program was built\n// with wao build.\nfunc instantiate%s(store *rt.Store, config *emscripten.Config%s) (*emscripten.Module, error) {\n", name, packed, name, hostParam)
	if len(host) != 0 {
		b.WriteString("\thosts := []emscripten.HostFunc{\n")
		for i := range host {
			writeHostFunc(&b, &host[i], methods[i])
		}
		b.WriteString("\t}\n")
	}
	fmt.Fprintf(&b, "\treturn emscripten.InstantiateCompiled(store, %q, config, %s)\n}\n", id, hostList)
	return b.String()
}

func writeHostFunc(b *strings.Builder, im *emscripten.ImportInfo, method string) {
	sig := &im.Sig
	fmt.Fprintf(b, "\t\t{Module: %q, Name: %q, Sig: rt.Sig{Params: %s, Results: %s}, Func: func(m *emscripten.Module, args, results []uint64) error {\n",
		im.Module, im.Name, kindList(sig.Params), kindList(sig.Results))
	args := []string{"m"}
	for k, kind := range sig.Params {
		args = append(args, fromBits(kind, fmt.Sprintf("args[%d]", k)))
	}
	call := fmt.Sprintf("host.%s(%s)", method, strings.Join(args, ", "))
	if len(sig.Results) == 0 {
		fmt.Fprintf(b, "\t\t\treturn %s\n\t\t}},\n", call)
		return
	}
	var names []string
	for k := range sig.Results {
		names = append(names, fmt.Sprintf("r%d", k))
	}
	fmt.Fprintf(b, "\t\t\t%s, err := %s\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n", strings.Join(names, ", "), call)
	for k, kind := range sig.Results {
		fmt.Fprintf(b, "\t\t\tresults[%d] = %s\n", k, toBits(kind, names[k]))
	}
	b.WriteString("\t\t\treturn nil\n\t\t}},\n")
}
