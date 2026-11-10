package emscripten

import (
	"errors"
	"fmt"
	"strings"

	"github.com/moriyoshi/wao/rt"
)

const (
	moduleEnv  = "env"
	moduleWASI = "wasi_snapshot_preview1"
)

// builtin is an import the runtime implements. sig uses Emscripten's notation:
// the result, then the parameters, with v for no result and p for a pointer.
type builtin struct {
	sig  string
	call func(m *Module, a []uint64) (uint64, error)
	// onFault is the result of a call that passed a bad pointer. When unset,
	// such a call traps.
	onFault uint64
	faults  bool
	// older is a signature an older Emscripten gave the import.
	older string
}

func negated(e Errno) uint64 { return uint64(uint32(-int32(e))) }

// sys wraps a system call, which returns a negated error number.
func sys(sig string, f func(m *Module, a []uint64) (int32, error)) builtin {
	return builtin{sig: sig, faults: true, onFault: negated(EFAULT), call: func(m *Module, a []uint64) (uint64, error) {
		v, err := f(m, a)
		if err != nil {
			v = -int32(errnoOf(err))
		}
		return uint64(uint32(v)), nil
	}}
}

// wasi wraps a WASI function, which returns an error number.
func wasi(sig string, f func(m *Module, a []uint64) error) builtin {
	return builtin{sig: sig, faults: true, onFault: uint64(EFAULT), call: func(m *Module, a []uint64) (uint64, error) {
		if err := f(m, a); err != nil {
			return uint64(errnoOf(err)), nil
		}
		return 0, nil
	}}
}

func plain(sig string, f func(m *Module, a []uint64) (uint64, error)) builtin {
	return builtin{sig: sig, call: f}
}

// or accepts an older Emscripten's signature too, where the result was
// dropped.
func (b builtin) or(older string) builtin {
	b.older = older
	return b
}

// findBuiltin returns the runtime's implementation of an import.
func findBuiltin(module, name string) (builtin, bool) {
	if b, ok := builtins[module+"."+name]; ok {
		return b, true
	}
	if module == moduleEnv {
		return dynamicBuiltin(name)
	}
	return builtin{}, false
}

// sigFor returns the signature to bind the builtin with for an import of type
// have, or false if it implements none that match.
func (b *builtin) sigFor(have rt.Sig) (rt.Sig, bool) {
	for _, s := range []string{b.sig, b.older} {
		if s == "" {
			continue
		}
		want := parseSig(s)
		if sameKinds(want.Params, have.Params) && sameKinds(want.Results, have.Results) {
			return want, true
		}
	}
	return rt.Sig{}, false
}

// builtins holds every import the runtime provides, keyed by module and name.
// Families named by their signature, such as invoke_*, are in dynamicBuiltin.
var builtins = map[string]builtin{}

func init() {
	for name, b := range map[string]builtin{
		"args_sizes_get":    wasi("ipp", wasiArgsSizes),
		"args_get":          wasi("ipp", wasiArgs),
		"environ_sizes_get": wasi("ipp", wasiEnvironSizes),
		"environ_get":       wasi("ipp", wasiEnviron),
		"clock_time_get":    wasi("iijp", wasiClockTime),
		"clock_res_get":     wasi("iip", wasiClockRes),
		"random_get":        wasi("ipp", wasiRandom),
		"sched_yield":       wasi("i", func(*Module, []uint64) error { return nil }),
		"fd_close":          wasi("ii", wasiClose),
		"fd_read":           wasi("iippp", wasiRead),
		"fd_write":          wasi("iippp", wasiWrite),
		"fd_pread":          wasi("iippjp", wasiPread),
		"fd_pwrite":         wasi("iippjp", wasiPwrite),
		"fd_seek":           wasi("iijip", wasiSeek),
		"fd_sync":           wasi("ii", wasiSync),
		"fd_fdstat_get":     wasi("iip", wasiFdstat),
		"proc_exit":         plain("vi", procExit),
	} {
		builtins[moduleWASI+"."+name] = b
	}
	for name, b := range map[string]builtin{
		"exit":                                plain("vi", procExit),
		"abort":                               plain("v", abort),
		"_abort_js":                           plain("v", abort),
		"__assert_fail":                       plain("vppip", assertFail),
		"emscripten_resize_heap":              plain("ip", resizeHeap),
		"emscripten_get_heap_max":             plain("p", heapMax),
		"emscripten_notify_memory_growth":     plain("vp", nothing),
		"_emscripten_runtime_keepalive_clear": plain("v", nothing),
		"emscripten_date_now":                 plain("d", dateNow),
		"emscripten_get_now":                  plain("d", getNow),
		"emscripten_get_now_res":              plain("d", getNowRes),
		"_emscripten_get_now_is_monotonic":    plain("i", func(*Module, []uint64) (uint64, error) { return 1, nil }),
		"emscripten_out":                      plain("vp", printTo(1)),
		"emscripten_err":                      plain("vp", printTo(2)),
		"emscripten_dbg":                      plain("vp", printTo(2)),
		"emscripten_console_log":              plain("vp", printTo(1)),
		"emscripten_console_warn":             plain("vp", printTo(2)),
		"emscripten_console_error":            plain("vp", printTo(2)),
		"_tzset_js":                           plain("vpppp", tzset),
		"_gmtime_js":                          plain("ijp", gmtime).or("vjp"),
		"_localtime_js":                       plain("ijp", localtime).or("vjp"),
		"_timegm_js":                          plain("jp", timegm),
		"_mktime_js":                          plain("jp", mktime),
		"__syscall_chdir":                     sys("ip", sysChdir),
		"__syscall_fchdir":                    sys("ii", sysFchdir),
		"__syscall_chmod":                     sys("ipi", sysChmod),
		"__syscall_fchmod":                    sys("iii", sysFchmod),
		"__syscall_fchmodat2":                 sys("iipii", sysFchmodat),
		"__syscall_rmdir":                     sys("ip", sysRmdir),
		"__syscall_dup":                       sys("ii", sysDup),
		"__syscall_dup3":                      sys("iiii", sysDup3),
		"__syscall_ioctl":                     sys("iiip", sysIoctl),
		"__syscall_getcwd":                    sys("ipp", sysGetcwd),
		"__syscall_truncate64":                sys("ipj", sysTruncate),
		"__syscall_ftruncate64":               sys("iij", sysFtruncate),
		"__syscall_stat64":                    sys("ipp", sysStat),
		"__syscall_lstat64":                   sys("ipp", sysLstat),
		"__syscall_fstat64":                   sys("iip", sysFstat),
		"__syscall_newfstatat":                sys("iippi", sysNewfstatat),
		"__syscall_getdents64":                sys("iipp", sysGetdents),
		"__syscall_fcntl64":                   sys("iiip", sysFcntl),
		"__syscall_openat":                    sys("iipip", sysOpenat),
		"__syscall_mkdirat":                   sys("iipi", sysMkdirat),
		"__syscall_unlinkat":                  sys("iipi", sysUnlinkat),
		"__syscall_renameat":                  sys("iipip", sysRenameat),
		"__syscall_symlinkat":                 sys("ipip", sysSymlinkat),
		"__syscall_readlinkat":                sys("iippp", sysReadlinkat),
		"__syscall_faccessat":                 sys("iipii", sysFaccessat),
		"__syscall_utimensat":                 sys("iippi", sysUtimensat),
		"__syscall_umask":                     sys("ii", sysUmask),
		"__syscall_fdatasync":                 sys("ii", sysFdatasync),
		"__syscall_fallocate":                 sys("iiijj", sysFallocate),
		"__syscall_fadvise64":                 sys("iijji", sysFadvise),
		"__syscall_statfs64":                  sys("ippp", sysStatfs),
		"__syscall_fstatfs64":                 sys("iipp", sysFstatfs),
		"__syscall_fchown32":                  sys("iiii", sysFchown),
		"__syscall_getuid32":                  sys("i", sysUserID),
		"__syscall_geteuid32":                 sys("i", sysUserID),
		"__syscall_getgid32":                  sys("i", sysUserID),
		"__syscall_getegid32":                 sys("i", sysUserID),
		"__syscall_poll":                      sys("ipii", sysPoll),
		"__syscall_poll_nonblocking":          sys("ipi", sysPoll),
	} {
		builtins[moduleEnv+"."+name] = b
	}
}

// parseSig converts Emscripten's signature notation.
func parseSig(s string) rt.Sig {
	var sig rt.Sig
	kind := func(c byte) byte {
		switch c {
		case 'i', 'p':
			return rt.I32
		case 'j':
			return rt.I64
		case 'f':
			return rt.F32
		case 'd':
			return rt.F64
		}
		panic("emscripten: bad signature " + s)
	}
	if s[0] != 'v' {
		sig.Results = []byte{kind(s[0])}
	}
	for i := 1; i < len(s); i++ {
		sig.Params = append(sig.Params, kind(s[i]))
	}
	return sig
}

// ImportKind classifies an import.
type ImportKind byte

const (
	ImportFunc ImportKind = iota
	ImportTable
	ImportMemory
	ImportGlobal
)

// ImportInfo describes one import of a module.
type ImportInfo struct {
	Module, Name string
	Kind         ImportKind
	Sig          rt.Sig // for functions
	// Global and Mutable describe a global.
	Global  byte
	Mutable bool
}

// ModuleInfo is what classification needs to know about a module.
type ModuleInfo struct {
	Imports []ImportInfo
	Exports []string
	// Dylink is the module's dylink.0 section, if it has one.
	Dylink *DylinkInfo
}

// Classification says who implements a module's imports.
type Classification struct {
	// Emscripten reports whether the module follows the Emscripten ABI.
	// Other modules are bound directly to rt.Imports.
	Emscripten bool
	Provided   []ImportInfo
	Host       []ImportInfo
}

// ImportError reports an import wao cannot serve.
type ImportError struct {
	Module, Name, Reason string
}

func (e *ImportError) Error() string {
	return fmt.Sprintf("import %s.%s: %s", e.Module, e.Name, e.Reason)
}

// ErrMinified reports a module whose import names were removed.
var ErrMinified = errors.New(`imports are minified (module "a"): wao needs the original names to know what each import does; rebuild with emcc -O2 or lower, because -O3, -Os and -Oz minify them`)

// markers are exports only an Emscripten link produces.
var markers = map[string]bool{
	"__wasm_call_ctors":            true,
	"__main_argc_argv":             true,
	"_emscripten_stack_restore":    true,
	"_emscripten_stack_alloc":      true,
	"emscripten_stack_get_current": true,
}

func isMinified(info *ModuleInfo) bool {
	if len(info.Imports) == 0 {
		return false
	}
	for i := range info.Imports {
		if info.Imports[i].Module != "a" || len(info.Imports[i].Name) > 3 {
			return false
		}
	}
	return true
}

func isEmscripten(info *ModuleInfo) bool {
	for _, name := range info.Exports {
		if markers[name] {
			return true
		}
	}
	for i := range info.Imports {
		if info.Imports[i].Module == moduleWASI {
			return true
		}
	}
	return false
}

// rejection explains why a host cannot implement an import, or returns "".
func rejection(name string) string {
	switch {
	case strings.HasPrefix(name, "emscripten_asm_const"), strings.HasPrefix(name, "_emscripten_asm_const"):
		return "the module embeds JavaScript with EM_ASM, which cannot run without a JavaScript engine"
	case strings.HasPrefix(name, "emscripten_run_script"), strings.HasPrefix(name, "emscripten_async_run_script"):
		return "the module runs JavaScript with emscripten_run_script, which cannot run without a JavaScript engine"
	case strings.HasPrefix(name, "_embind_"), strings.HasPrefix(name, "_emval_"):
		return "the module uses Embind, which needs a JavaScript engine"
	case strings.HasPrefix(name, invokePrefix), strings.HasPrefix(name, findMatchPrefix):
		return "the name does not encode a signature the way Emscripten's glue does"
	}
	return ""
}

// dylinkGlobal reports whether a dynamically linked module's global import is
// one the runtime provides.
func dylinkGlobal(im *ImportInfo) bool {
	if im.Kind != ImportGlobal || im.Global != rt.I32 {
		return false
	}
	switch im.Module {
	case moduleEnv:
		switch im.Name {
		case "__memory_base", "__table_base":
			return !im.Mutable
		case "__stack_pointer":
			return im.Mutable
		}
	case gotMem, gotFunc:
		return true
	}
	return false
}

func sigString(s rt.Sig) string {
	name := func(kinds []byte) string {
		parts := make([]string, len(kinds))
		for i, k := range kinds {
			parts[i] = map[byte]string{rt.I32: "i32", rt.I64: "i64", rt.F32: "f32", rt.F64: "f64"}[k]
		}
		return "(" + strings.Join(parts, ", ") + ")"
	}
	return name(s.Params) + " -> " + name(s.Results)
}

func sameKinds(a, b []byte) bool { return string(a) == string(b) }

// Classify decides who implements each import of a module, and reports every
// import that cannot be served at all.
//
// A function declared with EM_JS leaves no trace in a linked module: it looks
// like any other import, so it becomes a host method.
func Classify(info *ModuleInfo) (*Classification, error) {
	if isMinified(info) {
		return nil, ErrMinified
	}
	c := &Classification{Emscripten: isEmscripten(info)}
	if !c.Emscripten {
		return c, nil
	}
	var errs []error
	if info.Dylink != nil && len(info.Dylink.Needed) != 0 {
		errs = append(errs, fmt.Errorf("the module loads shared libraries at startup (%s), which wao cannot do", strings.Join(info.Dylink.Needed, ", ")))
	}
	for i := range info.Imports {
		im := &info.Imports[i]
		fail := func(reason string) { errs = append(errs, &ImportError{im.Module, im.Name, reason}) }
		if im.Kind != ImportFunc {
			switch {
			case im.Module == moduleEnv && im.Name == "memory" && im.Kind == ImportMemory,
				im.Module == moduleEnv && im.Name == "__indirect_function_table" && im.Kind == ImportTable,
				info.Dylink != nil && dylinkGlobal(im):
				c.Provided = append(c.Provided, *im)
			case im.Kind == ImportGlobal && info.Dylink == nil:
				fail("only a dynamically linked main module (with a dylink.0 section) can import globals")
			default:
				fail("only functions, env.memory, env.__indirect_function_table and a dynamically linked module's base, stack pointer and GOT globals can be imported")
			}
			continue
		}
		if b, ok := findBuiltin(im.Module, im.Name); ok {
			if _, ok := b.sigFor(im.Sig); !ok {
				fail(fmt.Sprintf("has type %s, but the runtime implements %s; was it built with an incompatible Emscripten version or -sWASM_BIGINT=0?", sigString(im.Sig), sigString(parseSig(b.sig))))
				continue
			}
			c.Provided = append(c.Provided, *im)
			continue
		}
		if reason := rejection(im.Name); reason != "" {
			fail(reason)
			continue
		}
		c.Host = append(c.Host, *im)
	}
	if len(errs) != 0 {
		return nil, errors.Join(errs...)
	}
	return c, nil
}
