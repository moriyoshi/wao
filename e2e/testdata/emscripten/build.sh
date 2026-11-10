#!/bin/sh
# Rebuilds the guest modules and their expected output with Docker. The SQLite
# amalgamation comes from the local module cache; fetch it first with
# `go mod download github.com/mattn/go-sqlite3@v1.14.28`.
set -e
sqlite=$(go env GOMODCACHE)/github.com/mattn/go-sqlite3@v1.14.28
cd "$(dirname "$0")"
docker run --rm --name wao-emcc-fixtures --cpuset-cpus 4-9 -u "$(id -u):$(id -g)" \
    -e HOME=/tmp -e EM_CACHE=/tmp/cache \
    -v "$PWD:/fixtures" -v "$sqlite:/sqlite:ro" -w /fixtures \
    emscripten/emsdk:7.0.0-arm64 sh build-guests.sh
