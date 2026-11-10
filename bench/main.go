// Command bench compares wao with other Wasm runtimes on the guest in
// guest/bench.wasm. Build it with `wao build`; see README in this directory.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bytecodealliance/wasmtime-go/v34"
	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/rt/emscripten"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

// runtime runs the guest once with args and returns its output.
type runtime struct {
	name    string
	prepare func(wasm []byte) (run func(args []string) (string, error), err error)
}

func waoRuntime([]byte) (func([]string) (string, error), error) {
	return func(args []string) (string, error) {
		store, err := rt.NewStore(8 << 20)
		if err != nil {
			return "", err
		}
		defer store.Close()
		var out bytes.Buffer
		m, err := instantiateBench(store, &emscripten.Config{Program: "bench", Args: args, Stdout: &out})
		if err != nil {
			return "", err
		}
		if code, err := m.Run(); err != nil || code != 0 {
			return "", fmt.Errorf("exit %d: %v", code, err)
		}
		return out.String(), nil
	}, nil
}

func wazeroRuntime(wasm []byte) (func([]string) (string, error), error) {
	ctx := context.Background()
	r := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigCompiler())
	wasi_snapshot_preview1.MustInstantiate(ctx, r)
	compiled, err := r.CompileModule(ctx, wasm)
	if err != nil {
		return nil, err
	}
	// Every env import fails with ENOSYS, as the guest never needs one.
	env := r.NewHostModuleBuilder("env")
	for _, f := range compiled.ImportedFunctions() {
		module, name, _ := f.Import()
		if module != "env" {
			continue
		}
		results := f.ResultTypes()
		env.NewFunctionBuilder().WithGoFunction(api.GoFunc(func(_ context.Context, stack []uint64) {
			if len(results) != 0 {
				stack[0] = api.EncodeI32(enosys)
			}
		}), f.ParamTypes(), results).Export(name)
	}
	if _, err := env.Instantiate(ctx); err != nil {
		return nil, err
	}
	return func(args []string) (string, error) {
		var out bytes.Buffer
		m, err := r.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithArgs(append([]string{"bench"}, args...)...).WithStdout(&out).WithName(""))
		var exit *sys.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 0 {
			err = nil
		}
		if m != nil {
			m.Close(ctx)
		}
		return out.String(), err
	}, nil
}

func wasmtimeRuntime(wasm []byte) (func([]string) (string, error), error) {
	engine := wasmtime.NewEngine()
	module, err := wasmtime.NewModule(engine, wasm)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "bench")
	if err != nil {
		return nil, err
	}
	return func(args []string) (string, error) {
		store := wasmtime.NewStore(engine)
		config := wasmtime.NewWasiConfig()
		config.SetArgv(append([]string{"bench"}, args...))
		stdout := filepath.Join(dir, "stdout")
		if err := config.SetStdoutFile(stdout); err != nil {
			return "", err
		}
		store.SetWasi(config)
		linker := wasmtime.NewLinker(engine)
		if err := linker.DefineWasi(); err != nil {
			return "", err
		}
		for _, im := range module.Imports() {
			ft := im.Type().FuncType()
			if im.Module() != "env" || ft == nil {
				continue
			}
			results := ft.Results()
			stub := wasmtime.NewFunc(store, ft, func(*wasmtime.Caller, []wasmtime.Val) ([]wasmtime.Val, *wasmtime.Trap) {
				if len(results) == 0 {
					return nil, nil
				}
				return []wasmtime.Val{wasmtime.ValI32(enosys)}, nil
			})
			if err := linker.Define(store, "env", *im.Name(), stub); err != nil {
				return "", err
			}
		}
		instance, err := linker.Instantiate(store, module)
		if err != nil {
			return "", err
		}
		_, err = instance.GetFunc(store, "_start").Call(store)
		var trap *wasmtime.Error
		if errors.As(err, &trap) {
			if code, ok := trap.ExitStatus(); ok && code == 0 {
				err = nil
			}
		}
		out, _ := os.ReadFile(stdout)
		return string(out), err
	}, nil
}

// enosys is what a stubbed system call returns.
const enosys = -52

var runtimes = []runtime{{"wao", waoRuntime}, {"wazero", wazeroRuntime}, {"wasmtime", wasmtimeRuntime}}

func main() {
	repeat := flag.Int("n", 5, "runs per workload; the fastest counts")
	only := flag.String("only", "", "comma-separated runtimes to run")
	flag.Parse()
	wasm, err := os.ReadFile("guest/bench.wasm")
	if err != nil {
		panic(err)
	}
	workloads := [][]string{{"none", "0"}, {"calls", "20000"}, {"memory", "20000"}, {"vector", "20000"}, {"sqlite", "100000"}}
	if flag.NArg() != 0 {
		workloads = [][]string{{"none", "0"}}
		for _, w := range flag.Args() {
			mode, n, _ := strings.Cut(w, "=")
			workloads = append(workloads, []string{mode, n})
		}
	}
	for _, r := range runtimes {
		if *only != "" && !strings.Contains(","+*only+",", ","+r.name+",") {
			continue
		}
		start := time.Now()
		run, err := r.prepare(wasm)
		if err != nil {
			fmt.Printf("%-9s prepare: %v\n", r.name, err)
			continue
		}
		fmt.Printf("%-9s prepare %8.1fms", r.name, float64(time.Since(start).Microseconds())/1000)
		var base time.Duration
		for _, w := range workloads {
			var times []time.Duration
			var output string
			for i := 0; i < *repeat; i++ {
				start := time.Now()
				out, err := run(w)
				times = append(times, time.Since(start))
				if err != nil {
					fmt.Printf("  %s: %v", w[0], err)
				}
				output = out
			}
			sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
			best := times[0]
			if w[0] == "none" {
				base = best
				fmt.Printf("  startup %7.2fms", float64(best.Microseconds())/1000)
				continue
			}
			fmt.Printf("  %s %8.1fms [%s]", w[0], float64((best-base).Microseconds())/1000, strings.Fields(output + " ? ? ?")[2])
		}
		fmt.Println()
	}
}
