# Runs inside the Emscripten image; see build.sh.
set -e
base="-O2 -sALLOW_MEMORY_GROWTH"
mkdir -p /tmp/g guests expected
build() { out=$1; shift; emcc $base "$@" -o /tmp/g/$out.js; cp /tmp/g/$out.wasm guests/; }
build hello src/hello.c
build files src/files.c
build memtime src/memtime.c
build faults src/faults.c
build hostcall src/hostcall.c -sERROR_ON_UNDEFINED_SYMBOLS=0
em++ $base src/cxx.cc -sEXIT_RUNTIME=1 -o /tmp/g/cxx.js; cp /tmp/g/cxx.wasm guests/
build hello_o0 -O0 src/hello.c
build hello_imported src/hello.c -sIMPORTED_MEMORY
build tz src/tz.c
build sql -I/sqlite src/sql.c /sqlite/sqlite3-binding.c -DSQLITE_THREADSAFE=0 -DSQLITE_OMIT_LOAD_EXTENSION -DSQLITE_ENABLE_FTS5
build sjlj src/sjlj.c
em++ $base -fexceptions src/eh.cc -o /tmp/g/eh.js; cp /tmp/g/eh.wasm guests/
build dylink -sMAIN_MODULE=2 src/dylink.c
build simd -msimd128 src/simd.c
# SQLite with the loops the compiler vectorizes; its output is sql's.
build sql_simd -msimd128 -I/sqlite src/sql.c /sqlite/sqlite3-binding.c -DSQLITE_THREADSAFE=0 -DSQLITE_OMIT_LOAD_EXTENSION -DSQLITE_ENABLE_FTS5
# Emscripten no longer links a main module as position-independent code, but
# modules built that way are still shipped (PGlite is one): link one with the
# PIC libraries the MAIN_MODULE build above put in the cache.
pic=/emsdk/upstream/emscripten/cache/sysroot/lib/wasm32-emscripten/pic
emcc -O2 -fPIC -c src/dylink.c -o /tmp/g/dylink_pic.o
/emsdk/upstream/bin/wasm-ld -o guests/dylink_pic.wasm /tmp/g/dylink_pic.o --experimental-pic -pie \
    --import-memory --import-table --export-dynamic --unresolved-symbols=import-dynamic --no-entry --strip-debug \
    --export=__wasm_call_ctors --export=_emscripten_stack_alloc --export=_emscripten_stack_restore \
    --export=emscripten_stack_get_current --export=setThrew --export-if-defined=__main_argc_argv \
    -L$pic -lstubs -lnoexit -lc -ldlmalloc -lemcc -lclang_rt.builtins -mllvm -enable-emscripten-sjlj
emcc -O2 -sSTANDALONE_WASM src/hello.c -o guests/hello_start.wasm
emcc -O3 src/hello.c -o /tmp/g/minified.js; cp /tmp/g/minified.wasm guests/
emcc -O2 src/emasm.c -o /tmp/g/emasm.js; cp /tmp/g/emasm.wasm guests/
em++ -O2 -fwasm-exceptions src/eh.cc -o /tmp/g/eh_wasm.js; cp /tmp/g/eh_wasm.wasm guests/

# Objects and libraries for the linker, which builds the same programs.
mkdir -p objects lib
for f in hello files memtime faults hostcall tz multi_a multi_b extra_1 extra_2 undef_data sig_a sig_b dup_a dup_b emasm emjs sjlj; do
  emcc -O2 -c src/$f.c -o objects/$f.o
done
for f in cxx multi_cc1 multi_cc2; do em++ -O2 -c src/$f.cc -o objects/$f.o; done
em++ -O2 -fexceptions -c src/eh.cc -o objects/eh.o
emcc -O2 -c -I/sqlite src/sql.c -o objects/sql.o
emcc -O2 -c /sqlite/sqlite3-binding.c -DSQLITE_THREADSAFE=0 -DSQLITE_OMIT_LOAD_EXTENSION -DSQLITE_ENABLE_FTS5 -o objects/sqlite3.o
rm -f lib/libextra.a
emar rcs lib/libextra.a objects/extra_1.o objects/extra_2.o
sysroot=/emsdk/upstream/emscripten/cache/sysroot/lib/wasm32-emscripten
for name in libc libdlmalloc libstubs libemcc libc++-noexcept libc++abi-noexcept; do cp $sysroot/$name.a lib/; done
cp "$(find /emsdk/upstream -name 'libclang_rt.builtins*.a' | head -1)" lib/libbuiltins.a
# The exception-enabled libc++ is large; keep only the members eh links.
em++ -O2 -fexceptions objects/eh.o -o /tmp/g/eh_trace.js -Wl,--trace > /tmp/g/trace.txt
for name in libc++ libc++abi; do
  rm -rf /tmp/g/$name && mkdir -p /tmp/g/$name
  members=$(sed -n "s|.*/$name\.a(\(.*\))\$|\1|p" /tmp/g/trace.txt | sort -u)
  (cd /tmp/g/$name && emar x $sysroot/$name.a $members)
  rm -f lib/$name-except.a
  (cd /tmp/g/$name && emar rcs /fixtures/lib/$name-except.a $members)
done
em++ $base objects/multi_a.o objects/multi_b.o objects/multi_cc1.o objects/multi_cc2.o lib/libextra.a -sEXPORTED_FUNCTIONS=_main,_multi_exported -o /tmp/g/multi.js

# Node runs the same modules under Emscripten's own JavaScript glue, which
# defines the output the runtime must reproduce.
expect() { name=$1; out=$2; shift 2; printf 'a line\n' | node /tmp/g/$name.js "$@" > expected/$out.txt 2> expected/$out.err || true; }
expect hello hello Hello 7
expect files files
expect memtime memtime
expect cxx cxx
expect sql sql
expect multi multi
expect hello_imported hello_imported Hello 7
expect sjlj sjlj
expect eh eh
expect dylink dylink
expect simd simd
for zone in America/New_York Asia/Tokyo Australia/Sydney; do
  TZ=$zone node /tmp/g/tz.js > expected/tz_$(basename $zone).txt
done
