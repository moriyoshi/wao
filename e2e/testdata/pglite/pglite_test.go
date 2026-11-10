// Package pglitetest runs PGlite, PostgreSQL built with Emscripten as a
// position-independent main module, compiled by wao. Its errors unwind with
// longjmp through invoke_*, and initdb drives postgres through callbacks the
// host places in the function table.
package pglitetest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/rt/emscripten"
)

const dataDir = "/tmp/pglite/data"

var env = []string{"PGDATA=" + dataDir, "HOME=/home/web_user", "USER=web_user", "PATH=/pglite/bin", "LC_ALL=C", "LANG=C", "ICU_DATA=/pglite/icu"}

// host refuses what PGlite's own glue would do with networking, timers and
// shared libraries.
type host struct{}

const enosys = -52

func (host) Getaddrinfo(*emscripten.Module, int32, int32, int32, int32) (int32, error) {
	return -4, nil
}
func (host) Getnameinfo(*emscripten.Module, int32, int32, int32, int32, int32, int32, int32) (int32, error) {
	return -4, nil
}
func (host) SyscallFchownat(*emscripten.Module, int32, int32, int32, int32, int32) (int32, error) {
	return 0, nil
}
func (host) DlopenJs(*emscripten.Module, int32) (int32, error)              { return 0, nil }
func (host) DlsymJs(*emscripten.Module, int32, int32, int32) (int32, error) { return 0, nil }
func (host) SyscallNewselect(*emscripten.Module, int32, int32, int32, int32, int32) (int32, error) {
	return enosys, nil
}
func (host) SetitimerJs(*emscripten.Module, int32, float64) (int32, error) { return 0, nil }
func (host) SyscallAccept4(*emscripten.Module, int32, int32, int32, int32, int32, int32) (int32, error) {
	return enosys, nil
}
func (host) SyscallBind(*emscripten.Module, int32, int32, int32, int32, int32, int32) (int32, error) {
	return enosys, nil
}
func (host) SyscallConnect(*emscripten.Module, int32, int32, int32, int32, int32, int32) (int32, error) {
	return enosys, nil
}
func (host) SyscallListen(*emscripten.Module, int32, int32, int32, int32, int32, int32) (int32, error) {
	return enosys, nil
}
func (host) SyscallRecvfrom(*emscripten.Module, int32, int32, int32, int32, int32, int32) (int32, error) {
	return enosys, nil
}
func (host) SyscallSendto(*emscripten.Module, int32, int32, int32, int32, int32, int32) (int32, error) {
	return enosys, nil
}
func (host) SyscallSocket(*emscripten.Module, int32, int32, int32, int32, int32, int32) (int32, error) {
	return enosys, nil
}

// loadAssets fills a filesystem from PGlite's file-packager bundle.
func loadAssets(t *testing.T) *emscripten.MemFS {
	dir := os.Getenv("WAO_PGLITE_ASSETS")
	var entries []struct {
		Filename   string
		Start, End int
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "pglite.manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(manifest, &entries); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "pglite.data"))
	if err != nil {
		t.Fatal(err)
	}
	fs := emscripten.NewMemFS()
	for _, e := range entries {
		if err := fs.WriteFile(e.Filename, data[e.Start:e.End]); err != nil {
			t.Fatal(e.Filename, err)
		}
		if strings.Contains(e.Filename, "/bin/") {
			fs.Chmod(e.Filename, 0o755)
		}
	}
	return fs
}

// command splits a shell command line at its first redirection.
func command(cmd string) []string {
	var args []string
	for _, f := range strings.Fields(cmd) {
		if strings.ContainsAny(f[:1], "<>|;&") || strings.HasPrefix(f, "2>") || strings.HasPrefix(f, "1>") {
			break
		}
		args = append(args, strings.Trim(f, `"'`))
	}
	return args
}

// withDataDir adds -D, which --single needs before the database name.
func withDataDir(args []string) []string {
	for _, a := range args {
		if a == "-D" {
			return args
		}
	}
	for i, a := range args {
		if a == "--single" && len(args) > i+1 && !strings.HasPrefix(args[len(args)-1], "-") {
			last := len(args) - 1
			return append(append(append([]string{}, args[:last]...), "-D", dataDir), args[last])
		}
	}
	return append(args, "-D", dataDir)
}

type runner struct {
	t   *testing.T
	fs  *emscripten.MemFS
	log bytes.Buffer
}

func (r *runner) cstring(m *emscripten.Module, s string) uint64 {
	p, err := m.Call("malloc", uint64(len(s)+1))
	if err != nil {
		r.t.Fatal(err)
	}
	copy(m.Memory()[p[0]:], s+"\x00")
	return p[0]
}

func (r *runner) fopen(m *emscripten.Module, name, mode string) (uint64, error) {
	f, err := m.Call("fopen", r.cstring(m, name), r.cstring(m, mode))
	if err != nil {
		return 0, err
	}
	return f[0], nil
}

var (
	unary  = rt.Sig{Params: []byte{rt.I32}, Results: []byte{rt.I32}}
	binary = rt.Sig{Params: []byte{rt.I32, rt.I32}, Results: []byte{rt.I32}}
)

// postgres runs one postgres process over the shared filesystem.
func (r *runner) postgres(args []string, stdin []byte) (int32, string) {
	store, err := rt.NewStore(64 << 20)
	if err != nil {
		r.t.Fatal(err)
	}
	defer store.Close()
	var out bytes.Buffer
	m, err := instantiatePglite(store, &emscripten.Config{Program: args[0], Args: args[1:], Env: env, FS: r.fs,
		Stdin: bytes.NewReader(stdin), Stdout: &out, Stderr: &r.log}, host{})
	if err != nil {
		r.t.Fatal(err)
	}
	// Importing collations runs "locale -a" through popen.
	popen, err := m.AddFunction(binary, func(m *emscripten.Module, a, res []uint64) error {
		cmd, _ := m.ReadString(uint32(a[0]))
		if !strings.HasPrefix(cmd, "locale -a") {
			return nil
		}
		r.fs.WriteFile("/tmp/.locales", []byte("C\nC.UTF-8\nPOSIX\n"))
		f, err := r.fopen(m, "/tmp/.locales", "r")
		res[0] = f
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	pclose, err := m.AddFunction(unary, func(m *emscripten.Module, a, _ []uint64) error {
		_, err := m.Call("fclose", a[0])
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	m.Call("pgl_set_popen_fn", uint64(popen))
	m.Call("pgl_set_pclose_fn", uint64(pclose))
	code, err := m.Run()
	if err != nil {
		r.t.Errorf("postgres %v: %v", args, err)
	}
	return code, out.String()
}

// initdb runs initdb, whose system and popen start postgres processes.
func (r *runner) initdb() int32 {
	store, err := rt.NewStore(16 << 20)
	if err != nil {
		r.t.Fatal(err)
	}
	defer store.Close()
	args := []string{"--allow-group-access", "--encoding=UTF8", "--locale=C.UTF-8", "--locale-provider=libc", "--auth=trust", "-D", dataDir, "-U", "web_user"}
	m, err := instantiateInitdb(store, &emscripten.Config{Program: "/pglite/bin/initdb", Args: args, Env: env, FS: r.fs, Stdout: &r.log, Stderr: &r.log}, host{})
	if err != nil {
		r.t.Fatal(err)
	}
	var pending []string
	var last int32
	system, err := m.AddFunction(unary, func(m *emscripten.Module, a, res []uint64) error {
		cmd, _ := m.ReadString(uint32(a[0]))
		code := int32(0)
		if !strings.Contains(cmd, "--check") {
			code, _ = r.postgres(withDataDir(command(cmd)), nil)
		}
		res[0] = uint64(uint32(code))
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	popen, err := m.AddFunction(binary, func(m *emscripten.Module, a, res []uint64) error {
		cmd, _ := m.ReadString(uint32(a[0]))
		mode, _ := m.ReadString(uint32(a[1]))
		args := withDataDir(command(cmd))
		var err error
		if mode == "r" {
			var out string
			last, out = r.postgres(args, nil)
			r.fs.WriteFile("/tmp/.popen_output", []byte(out))
			res[0], err = r.fopen(m, "/tmp/.popen_output", "r")
			return err
		}
		pending = args
		res[0], err = r.fopen(m, "/tmp/.popen_input", "w")
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	pclose, err := m.AddFunction(unary, func(m *emscripten.Module, a, res []uint64) error {
		if _, err := m.Call("fclose", a[0]); err != nil {
			return err
		}
		if pending != nil {
			input, _ := r.fs.ReadFile("/tmp/.popen_input")
			last, _ = r.postgres(pending, input)
			pending = nil
		}
		res[0] = uint64(uint32(last))
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	for name, fn := range map[string]uint32{"pgl_set_system_fn": system, "pgl_set_popen_fn": popen, "pgl_set_pclose_fn": pclose} {
		if _, err := m.Call(name, uint64(fn)); err != nil {
			r.t.Fatal(err)
		}
	}
	code, err := m.Run()
	if err != nil {
		r.t.Fatal(err)
	}
	return code
}

func TestVersion(t *testing.T) {
	r := &runner{t: t, fs: emscripten.NewMemFS()}
	code, out := r.postgres([]string{"/pglite/bin/postgres", "--version"}, nil)
	if code != 0 || !strings.HasPrefix(out, "postgres (PostgreSQL) ") {
		t.Errorf("code %d, stdout %q", code, out)
	}
}

func TestSingleUser(t *testing.T) {
	r := &runner{t: t, fs: loadAssets(t)}
	// initdb stops at the first extension, which PGlite loads as a side
	// module: wao does not load shared libraries.
	r.initdb()
	if !strings.Contains(r.log.String(), `could not load library "/pglite/lib/postgresql/dict_snowball.so"`) {
		t.Errorf("initdb did not reach the extensions:\n%s", r.log.String())
	}
	if _, err := r.fs.Stat(dataDir + "/global/pg_control"); err != nil {
		t.Fatalf("no cluster: %v", err)
	}
	r.log.Reset()
	sql := strings.Join([]string{
		"SELECT 1/0;",
		"SELECT 2 + 2 AS four;",
		"CREATE TABLE t (id int primary key, name text);",
		"INSERT INTO t SELECT g, 'n' || g FROM generate_series(1, 1000) g;",
		"INSERT INTO t VALUES (1, 'dup');",
		"SELECT count(*), max(name) FROM t;",
		"SELECT sum(length(repeat(md5(g::text), 100))) FROM generate_series(1, 20000) g;",
	}, "\n\n") + "\n"
	code, out := r.postgres([]string{"/pglite/bin/postgres", "--single", "-F", "-O", "-j", "-c", "search_path=public", "-D", dataDir, "template1"}, []byte(sql))
	if code != 0 {
		t.Errorf("exit status %d", code)
	}
	for _, want := range []string{`four = "4"`, `count = "1000"`, `max = "n999"`, `sum = "64000000"`} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %s:\n%s", want, out)
		}
	}
	for _, want := range []string{"ERROR:  division by zero", `ERROR:  duplicate key value violates unique constraint "t_pkey"`} {
		if !strings.Contains(r.log.String(), want) {
			t.Errorf("stderr lacks %s:\n%s", want, r.log.String())
		}
	}
}
