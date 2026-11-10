# wao

wao compiles WebAssembly ahead of time into native code that links into an
ordinary Go program. It targets modules built with Emscripten. You ship the
Wasm with your Go package, and `wao build` turns it into machine code when the
program is built. The guest runs as native code, with no interpreter or JIT
at run time, and the program does not need cgo.

Code generation uses nyanjit.

> **Status:** early and experimental. linux/arm64 and linux/amd64 are
> supported; elsewhere the runtime builds but reports `rt.ErrNotCompiled`.
> nyanjit is unpublished, so building wao needs a nyanjit checkout next to
> this repository (see `go.mod`).

## How it works

1. **`wao pack`** wraps a `.wasm` file in a `*_wasip1_armbe.syso` container
   and writes a Go binding next to it. Go ships `.syso` files with a module, so
   the Wasm travels with `go get`. No toolchain targets that OS and
   architecture pair, so the file never reaches a linker.
2. The binding compiles without wao. A plain `go build` succeeds, and
   instantiating the module returns `rt.ErrNotCompiled`.
3. **`wao build`**, **`wao test`** and **`wao run`** wrap the matching `go`
   commands. They find every packed module in the build, including modules in
   dependencies, and compile each one to native code. Then they run `go` with
   a generated module and an overlay that link the code in. Your source tree
   and `go.mod` stay untouched; generated files go in `.wao/` at the module
   root.

Compiled guest code runs on its own stack, and it traps on out-of-bounds
memory access by default. The Go scheduler can preempt it like Go code: the
runtime's preemption signal stops it wherever it is, so, as for Go code,
`GODEBUG=asyncpreemptoff=1` leaves its loops unpreempted.

## Installing

wao needs Go 1.27, and the commands it wraps need a `go` command with the
November 2026 linker-input security fixes: go1.26.11, go1.27.4 or later.
`wao build`, `test`, `run` and `compile` refuse an older one, since they link
`.syso` files and build every dependency, whose cgo flags and linker inputs
could otherwise run code at build time.

With nyanjit checked out at `../nyanjit`:

```sh
go install ./cmd/wao
```

Programs that use packed modules depend on the runtime module only:

```sh
go get github.com/moriyoshi/wao/rt
```

## Usage

### Pack an Emscripten module

Build the module with emcc at `-O2` or lower. Higher levels minify import
names, and wao needs those names to know what each import does.

```sh
emcc -O2 -sALLOW_MEMORY_GROWTH hello.c -o hello.js
wao pack -o hello_wasip1_armbe.syso hello.wasm
```

This writes `hello_wasip1_armbe.syso` and `hello_wao.go`. The binding defines
`instantiateHello`:

```go
store, err := rt.NewStore(8 << 20) // guest stack size in bytes
if err != nil {
	return err
}
defer store.Close()

m, err := instantiateHello(store, &emscripten.Config{
	Args:   []string{"Hello"},
	Stdout: os.Stdout,
	Stderr: os.Stderr,
})
if err != nil {
	return err
}
code, err := m.Run() // runs main and returns its exit status
```

`emscripten.Config` sets the guest's arguments, environment, standard streams,
filesystem (an in-memory `MemFS` by default) and time zone. Call exported
functions with `m.Call`, and read guest memory with `m.Memory` and
`m.ReadString`.

### Provide host functions

`rt/emscripten` is a Go port of the parts of Emscripten's JavaScript glue that
modules rely on: WASI, system calls over a virtual filesystem, heap growth,
time and program startup. If a module imports anything else, such as an
`extern` function you implement or an `EM_JS` function, `wao pack` generates
an interface for it. The instantiation function then takes an implementation:

```c
extern int32_t host_add(int32_t a, int32_t b);
```

```go
type hostImpl struct{}

func (hostImpl) HostAdd(m *emscripten.Module, a, b int32) (int32, error) {
	return a + b, nil
}

m, err := instantiateHostcall(store, config, hostImpl{})
```

A missing method is a Go compile error. If a method returns an error, the
guest call is abandoned.

### Link relocatable objects

`wao pack` can also link objects and archives from `emcc -c` and `emar`.
Linking follows wasm-ld, with one difference: a function signature mismatch is
an error, where wasm-ld would emit a trap stub. Name Emscripten's system
libraries yourself. `main` and functions marked `EMSCRIPTEN_KEEPALIVE` are
exported automatically; add `-export name` for any other function Go calls:

```sh
wao pack -o sql_wasip1_armbe.syso \
    sql.o sqlite3.o libc.a libdlmalloc.a libstubs.a libemcc.a
```

Linking happens at pack time, so each packed module is self-contained. Two Go
packages cannot share symbols or a C library between their modules.

### Build, test and run

```sh
wao build ./cmd/myprog
wao test ./...
wao run . -flag value
```

These commands accept the usual `go` flags, except `-modfile` and `-overlay`,
which wao sets itself. Builds need a Go module and do not support workspaces,
so set `GOWORK=off` if you use one. Native code is cached in `.wao/` and
rebuilt when the Wasm, wao itself or the target changes.

wao compiles for the `go` command's target, so `GOARCH=amd64 wao build` works
from an arm64 machine and the other way round. The code assumes no more of the
CPU than the Go code does: the level `GOAMD64` or `GOARM64` names, not the CPU
of the machine running wao.

### Other commands

```sh
wao inspect hello.wasm          # summarize a module or container, and its imports
wao compile -o dir hello.wasm   # write the generated package without building
```

`wao compile --unsafe-no-bounds-check` omits linear-memory bounds checks. With
that flag, an out-of-range access crashes the process instead of trapping.

## Repository layout

| Path              | Contents                                                     |
| ----------------- | ------------------------------------------------------------ |
| `cmd/wao`         | The command-line tool                                        |
| `wasm`            | Wasm binary decoder and validator                            |
| `link`            | Linker for relocatable Wasm objects and archives             |
| `lower`           | Compiles Wasm to native code through nyanjit                 |
| `objfile`         | Writes the native objects handed to the Go linker            |
| `gen`             | Writes the Go package that links a compiled module           |
| `container`       | The `.syso` container format                                 |
| `rt`              | Runtime (a separate module): stacks, exits, tables, memory   |
| `rt/emscripten`   | Go port of Emscripten's JavaScript glue                      |
| `e2e`             | End-to-end tests with real Emscripten output and the Go toolchain |

## Testing

```sh
go test ./...
```

The end-to-end fixtures in `e2e/testdata/emscripten` are checked in. To
rebuild them with Docker (`emscripten/emsdk:7.0.0-arm64`), run
`e2e/testdata/emscripten/build.sh`. Each fixture's expected output comes from
running it under Node with Emscripten's own glue.

These environment variables control the heavier tests:

- `WAO_STRESS` sets how long each `TestLinkMatrix` case stresses a guest under
  the Go runtime (default `20s`). The cases cover internal, external and PIE
  linking, cgo, `GOGC=1` and the race detector.
- `WAO_REAL_WASM` is a colon-separated list of `.wasm` files for
  `TestCompileRealModules` to compile. If it is unset, the test is skipped.
- `WAO_AMD64_ROOT` names an x86-64 root filesystem. On a non-amd64 machine,
  `TestEmscriptenAmd64` then cross-compiles the Emscripten suite for amd64 and
  runs it under `qemu-x86_64 -L $WAO_AMD64_ROOT`.

## License

wao is licensed under the [Apache License, Version 2.0](LICENSE). See
[NOTICE](NOTICE) for third-party code and test data, and their licenses.
