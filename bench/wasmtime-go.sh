#!/bin/sh
# Prepares the copy of wasmtime-go the benchmark builds with: the module from
# the module cache, with the LLVM bitcode taken out of its prebuilt library.
# Since go1.26.11 and go1.27.4 the go command refuses linker inputs carrying
# LTO sections (CVE-2026-97038), and every wasmtime-go release ships
# libwasmtime.a with .llvmbc sections, which only link-time optimization
# reads; removing them leaves the machine code as it was. go.mod points
# wasmtime-go at the copy with a replace directive.
set -e
cd "$(dirname "$0")"
module=github.com/bytecodealliance/wasmtime-go/v34
version=v34.0.0
dest=.wasmtime-go
src=$(GOFLAGS=-mod=mod go mod download -json "$module@$version" | sed -n 's/^[[:space:]]*"Dir": "\(.*\)",$/\1/p')
if [ -z "$src" ]; then
  echo "wasmtime-go.sh: cannot find $module@$version" >&2
  exit 1
fi
case "$(go env GOOS)/$(go env GOARCH)" in
linux/arm64) lib=linux-aarch64 ;;
linux/amd64) lib=linux-x86_64 ;;
*)
  echo "wasmtime-go.sh: the benchmark runs on linux/arm64 and linux/amd64" >&2
  exit 1
  ;;
esac
rm -rf "$dest"
cp -R "$src" "$dest"
chmod -R u+w "$dest"
# objcopy needs to know the target: the host's binutils handles its own.
objcopy --remove-section=.llvmbc --remove-section=.llvmcmd "$dest/build/$lib/libwasmtime.a"
echo "wasmtime-go.sh: $dest ready, bitcode removed from build/$lib/libwasmtime.a"
