# Benchmarks

`bench` runs one guest, `guest/bench.wasm`, on wao, wazero and wasmtime and
prints the best of several runs of each workload, minus the time to start a
run that does nothing. The workloads bracket the answer, as a micro and a
realistic benchmark should:

- `calls`: small non-inlined functions (`fib`, a mixing function);
- `memory`: struct and array traffic in a particle loop, where bounds checks
  matter most;
- `vector`: loops the compiler vectorizes, since the guest is built with
  `-msimd128`: float multiply-add, byte blending, integer shifts and maxima;
- `sqlite`: inserts into and range queries on an in-memory SQLite database.

Each prints a checksum, which must agree across runtimes.

    cd bench
    ./wasmtime-go.sh                             # once: a linkable wasmtime-go
    GOPROXY=off CGO_ENABLED=1 wao build -o bench.bin .
    taskset -c 12-15 ./bench.bin -n 5            # or: -only wao  sqlite=50000

`wao build --unsafe-no-bounds-check` shows what bounds checks cost.
`guest/build.sh` rebuilds the guests; `guest/invoke.c` measures `invoke_*`,
the import Emscripten routes calls through inside setjmp and try scopes.

`wasmtime-go.sh` copies wasmtime-go into `.wasmtime-go`, which `go.mod`
replaces it with, and removes the LLVM bitcode from its prebuilt library:
since go1.26.11 and go1.27.4 the go command refuses to link a library with LTO
sections, and the bitcode only serves link-time optimization. It needs the
host's `objcopy` and the module in the module cache.

This is its own module so the main one does not depend on wazero or wasmtime.
