#!/bin/sh
# Rebuilds the benchmark guests with Docker. SQLite comes from the local module
# cache; fetch it first with `go mod download github.com/mattn/go-sqlite3@v1.14.28`.
set -e
sqlite=$(go env GOMODCACHE)/github.com/mattn/go-sqlite3@v1.14.28
cd "$(dirname "$0")"
docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e EM_CACHE=/tmp/cache \
    -v "$PWD:/w" -v "$sqlite:/sqlite:ro" -w /w emscripten/emsdk:7.0.0-arm64 sh -c '
flags="-O2 -msimd128 -sALLOW_MEMORY_GROWTH -I/sqlite -DSQLITE_THREADSAFE=0 -DSQLITE_OMIT_LOAD_EXTENSION"
emcc $flags -sSTANDALONE_WASM bench.c /sqlite/sqlite3-binding.c -o bench.wasm
emcc -O2 invoke.c -o /tmp/invoke.js && cp /tmp/invoke.wasm invoke.wasm'
