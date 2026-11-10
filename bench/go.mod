module github.com/moriyoshi/wao/bench

go 1.25.0

require (
	github.com/bytecodealliance/wasmtime-go/v34 v34.0.0
	github.com/moriyoshi/wao/rt v0.0.0
	github.com/tetratelabs/wazero v1.11.0
)

require golang.org/x/sys v0.38.0 // indirect

replace github.com/moriyoshi/wao/rt => ../rt

// wasmtime-go.sh makes this copy, without the LLVM bitcode go refuses to link.
replace github.com/bytecodealliance/wasmtime-go/v34 => ./.wasmtime-go
