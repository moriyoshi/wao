// Package emscripten runs modules built with Emscripten. It provides the parts
// of Emscripten's JavaScript glue that a linked module relies on, in Go: WASI,
// system calls over a virtual filesystem, heap growth, time and program
// startup.
package emscripten

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/moriyoshi/wao/rt"
)

// Config sets up a module's environment. The zero value gives a program no
// arguments, an empty environment and standard streams that read nothing and
// discard output, with an empty in-memory filesystem and UTC as local time.
type Config struct {
	// Args holds the arguments after the program name.
	Args []string
	// Program is argv[0]; it defaults to "this.program".
	Program string
	// Env lists environment variables as KEY=VALUE.
	Env            []string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// FS is the filesystem the guest sees; it defaults to a new MemFS.
	FS FS
	// Location is the guest's local time zone; it defaults to UTC.
	Location *time.Location
	// StackSize is the C stack of a dynamically linked main module; it
	// defaults to DefaultStackSize. Other modules carry their own.
	StackSize uint32
}

// HostFunc is a Go implementation of an import, normally created by the code
// wao pack generates. It may reuse args for results only after reading them.
type HostFunc struct {
	Module, Name string
	Sig          rt.Sig
	Func         func(m *Module, args, results []uint64) error
}

// ExitError reports that the guest called exit.
type ExitError struct{ Code int32 }

func (e *ExitError) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

// AbortError reports that the guest aborted.
type AbortError struct{ Message string }

func (e *AbortError) Error() string { return "aborted: " + e.Message }

// Module is an instantiated Emscripten module.
type Module struct {
	in     *rt.Instance
	desc   *rt.ModuleDesc
	config Config
	hosts  map[string]*HostFunc
	files  *descriptors
	cwd    string
	umask  uint32
	start  time.Time
	// table is the indirect function table, if the module has one.
	table   *rt.Table
	exports map[string]uint32
	eh      exceptions
	dylink  *dylink
}

// InstantiateCompiled creates an instance of the linked module identified by
// id and runs its constructors. It returns rt.ErrNotCompiled when the module
// was not compiled into the program.
func InstantiateCompiled(store *rt.Store, id string, config *Config, hosts []HostFunc) (*Module, error) {
	desc, base, err := rt.Compiled(id)
	if err != nil {
		return nil, err
	}
	m := &Module{desc: desc, hosts: make(map[string]*HostFunc, len(hosts)), cwd: "/", umask: 0o022, start: time.Now()}
	if config != nil {
		m.config = *config
	}
	if m.config.Program == "" {
		m.config.Program = "this.program"
	}
	if m.config.FS == nil {
		m.config.FS = NewMemFS()
	}
	if m.config.Location == nil {
		m.config.Location = time.UTC
	}
	m.files = newDescriptors(&m.config)
	for i := range hosts {
		m.hosts[hosts[i].Module+"."+hosts[i].Name] = &hosts[i]
	}
	m.eh.catching = catchesExceptions(desc)
	if m.dylink, err = newDylink(desc, m.config.StackSize); err != nil {
		return nil, err
	}
	if _, err := store.Instantiate(desc, base, (*imports)(m)); err != nil {
		return nil, err
	}
	m.exports = map[string]uint32{}
	for _, e := range desc.Exports {
		if e.Kind == rt.ExportFunc {
			m.exports[e.Name] = e.Index
		}
	}
	if len(desc.Tables) != 0 {
		m.table, _ = m.in.Table(0)
	}
	if m.dylink != nil {
		if err := m.dylink.resolve(m); err != nil {
			return nil, err
		}
		if _, ok := m.export("__wasm_apply_data_relocs"); ok {
			if _, err := m.callExport("__wasm_apply_data_relocs"); err != nil {
				return nil, fmt.Errorf("__wasm_apply_data_relocs: %w", err)
			}
		}
	}
	if err := m.initialize(); err != nil {
		return nil, err
	}
	return m, nil
}

// imports presents a Module as the import source of its instance.
type imports Module

// Bind implements rt.Binder.
func (i *imports) Bind(in *rt.Instance) {
	i.in = in
	in.AdoptMemory()
}

// Func implements rt.Imports.
func (i *imports) Func(module, name string) (rt.FuncImport, bool) {
	m := (*Module)(i)
	if h := m.hosts[module+"."+name]; h != nil {
		return rt.FuncImport{Sig: h.Sig, Func: func(args, results []uint64) error { return h.Func(m, args, results) }}, true
	}
	b, ok := findBuiltin(module, name)
	if !ok {
		return rt.FuncImport{}, false
	}
	for k := range m.desc.Imports {
		if im := &m.desc.Imports[k]; im.Module == module && im.Name == name {
			sig, ok := b.sigFor(m.desc.Sigs[im.Sig])
			if !ok {
				return rt.FuncImport{}, false
			}
			return b.bind(m, sig), true
		}
	}
	return rt.FuncImport{}, false
}

// Memory implements rt.Imports.
func (i *imports) Memory(module, name string) (*rt.Memory, bool) {
	if module != moduleEnv || name != "memory" || i.desc.Memory == nil {
		return nil, false
	}
	limits := i.desc.Memory.Limits
	if i.dylink != nil {
		limits.Min = max(limits.Min, i.dylink.memoryPages())
	}
	memory, err := rt.NewMemory(limits)
	return memory, err == nil
}

// Table implements rt.Imports.
func (i *imports) Table(module, name string) (*rt.Table, bool) {
	if module != moduleEnv || name != "__indirect_function_table" {
		return nil, false
	}
	for k := range i.desc.Tables {
		if d := &i.desc.Tables[k]; d.Import != nil && d.Import.Module == module && d.Import.Name == name {
			limits := d.Limits
			if i.dylink != nil {
				limits.Min = max(limits.Min, i.dylink.tableLength())
			}
			return rt.NewTable(d.Elem, limits), true
		}
	}
	return nil, false
}

// Global implements rt.Imports.
func (i *imports) Global(module, name string) (*rt.Global, bool) {
	if i.dylink == nil {
		return nil, false
	}
	return i.dylink.global(module, name)
}

// fault is the panic value for a guest pointer outside linear memory.
type fault struct{}

func (b *builtin) bind(m *Module, sig rt.Sig) rt.FuncImport {
	return rt.FuncImport{Sig: sig, Func: func(args, results []uint64) (err error) {
		defer func() {
			r := recover()
			if r == nil {
				return
			}
			if _, ok := r.(fault); !ok {
				panic(r)
			}
			if !b.faults {
				err = &rt.TrapError{Code: rt.TrapMemoryOutOfBounds}
				return
			}
			results[0] = b.onFault
		}()
		v, err := b.call(m, args)
		if err != nil {
			return err
		}
		if len(results) != 0 {
			results[0] = v
		}
		return nil
	}}
}

// initialize prepares the stack and runs constructors, as the JavaScript glue
// does. A module with _start runs its constructors when it starts.
func (m *Module) initialize() error {
	if _, ok := m.in.FindExport("_start", rt.ExportFunc); ok {
		return nil
	}
	for _, name := range []string{"emscripten_stack_init", "_initialize", "__wasm_call_ctors"} {
		if _, ok := m.export(name); !ok {
			continue
		}
		if _, err := m.callExport(name); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if name == "_initialize" {
			return nil
		}
	}
	return nil
}

// Instance returns the underlying instance.
func (m *Module) Instance() *rt.Instance { return m.in }

// Memory returns the guest's linear memory. A slice obtained earlier stays
// valid when memory grows, but does not cover the new pages.
func (m *Module) Memory() []byte { return m.in.Memory.Bytes() }

// Call invokes an exported function with raw value bits. A pointer or i32 is
// the value's low 32 bits; floats use math.Float64bits and math.Float32bits.
func (m *Module) Call(name string, args ...uint64) ([]uint64, error) {
	return m.in.Invoke(name, args)
}

// ReadString returns the NUL-terminated string at ptr.
func (m *Module) ReadString(ptr uint32) (s string, err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(fault); !ok {
				panic(r)
			}
			err = EFAULT
		}
	}()
	return m.cstring(ptr), nil
}

// Run runs the program's entry point and returns its exit status. The error
// is non-nil only if the program did not exit normally.
func (m *Module) Run() (int32, error) {
	code, err := m.enter()
	var exit *ExitError
	if errors.As(err, &exit) {
		return exit.Code, nil
	}
	if err != nil {
		return 0, err
	}
	// Only returning from main skips exit's own cleanup.
	if err := m.finish(); err != nil {
		var exit *ExitError
		if errors.As(err, &exit) {
			return exit.Code, nil
		}
		return code, err
	}
	return code, nil
}

func (m *Module) enter() (int32, error) {
	if _, ok := m.in.FindExport("_start", rt.ExportFunc); ok {
		_, err := m.in.Invoke("_start", nil)
		return 0, err
	}
	name := "__main_argc_argv"
	fn, ok := m.in.FindExport(name, rt.ExportFunc)
	if !ok {
		name = "main"
		if fn, ok = m.in.FindExport(name, rt.ExportFunc); !ok {
			return 0, errors.New("emscripten: the module has no entry point")
		}
	}
	var args []uint64
	if len(m.in.FuncSig(fn).Params) >= 2 {
		saved, err := m.stackSave()
		if err != nil {
			return 0, err
		}
		defer m.stackRestore(saved)
		argc, argv, err := m.pushArguments()
		if err != nil {
			return 0, err
		}
		args = []uint64{argc, argv}
	} else if len(m.in.FuncSig(fn).Params) != 0 {
		return 0, fmt.Errorf("emscripten: %s has an unexpected signature", name)
	}
	results, err := m.in.Invoke(name, args)
	if err != nil {
		return 0, err
	}
	if len(results) == 0 {
		return 0, nil
	}
	return int32(results[0]), nil
}

// finish runs what the glue's exitRuntime does for a program that returned.
func (m *Module) finish() error {
	if _, ok := m.in.FindExport("__funcs_on_exit", rt.ExportFunc); ok {
		if _, err := m.callExport("__funcs_on_exit"); err != nil {
			return err
		}
	}
	if _, ok := m.in.FindExport("fflush", rt.ExportFunc); ok {
		if _, err := m.callExport("fflush", 0); err != nil {
			return err
		}
	}
	return nil
}

// export finds an exported function.
func (m *Module) export(name string) (uint32, bool) {
	fn, ok := m.exports[name]
	return fn, ok
}

// callExport calls an exported function and returns its first result.
func (m *Module) callExport(name string, args ...uint64) (uint64, error) {
	fn, ok := m.exports[name]
	if !ok {
		return 0, fmt.Errorf("emscripten: the module does not export %s", name)
	}
	r, err := m.in.InvokeIndex(fn, args)
	if err != nil || len(r) == 0 {
		return 0, err
	}
	return r[0], nil
}

func (m *Module) stackSave() (uint64, error) {
	if m.dylink != nil {
		return m.dylink.globals["__stack_pointer"].Get(), nil
	}
	return m.callExport("emscripten_stack_get_current")
}

func (m *Module) stackRestore(sp uint64) error {
	if m.dylink != nil {
		m.dylink.globals["__stack_pointer"].Set(sp)
		return nil
	}
	_, err := m.callExport("_emscripten_stack_restore", sp)
	return err
}

func (m *Module) stackAlloc(n uint32) (uint32, error) {
	r, err := m.callExport("_emscripten_stack_alloc", uint64(n))
	return uint32(r), err
}

// appendFunction adds a function to the end of the table and returns its
// index, which is the guest's function pointer.
func (m *Module) appendFunction(ref uint64) (uint32, error) {
	if m.table == nil {
		return 0, errors.New("emscripten: the module has no function table")
	}
	index, err := m.table.Grow(1, ref)
	if err != nil {
		return 0, err
	}
	if index < 0 {
		return 0, errors.New("emscripten: the function table cannot grow; link with -sALLOW_TABLE_GROWTH")
	}
	return uint32(index), nil
}

// AddFunction places a Go function in the function table, as the glue's
// addFunction does, and returns the function pointer the guest calls it by.
// A bad pointer passed to the memory helpers inside fn traps.
func (m *Module) AddFunction(sig rt.Sig, fn func(m *Module, args, results []uint64) error) (uint32, error) {
	ref := m.in.Store.NewFunc(sig, func(args, results []uint64) (err error) {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(fault); !ok {
					panic(r)
				}
				err = &rt.TrapError{Code: rt.TrapMemoryOutOfBounds}
			}
		}()
		return fn(m, args, results)
	})
	return m.appendFunction(ref)
}

// pushArguments builds argv on the guest's stack.
func (m *Module) pushArguments() (argc, argv uint64, err error) {
	args := append([]string{m.config.Program}, m.config.Args...)
	array, err := m.stackAlloc(uint32(len(args)+1) * 4)
	if err != nil {
		return 0, 0, err
	}
	for i, arg := range args {
		ptr, err := m.stackAlloc(uint32(len(arg)) + 1)
		if err != nil {
			return 0, 0, err
		}
		copy(m.Memory()[ptr:], arg+"\x00")
		m.putU32(array+uint32(i)*4, ptr)
	}
	m.putU32(array+uint32(len(args))*4, 0)
	return uint64(len(args)), uint64(array), nil
}
