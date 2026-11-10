package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/moriyoshi/nyanjit/backend/abi"
	"github.com/moriyoshi/wao/container"
	"github.com/moriyoshi/wao/gen"
	"github.com/moriyoshi/wao/lower"
)

const (
	workDir = ".wao"
	// genModule sorts before ordinary module paths: Go initializes ready
	// packages in import-path order, so generated packages register before a
	// library that instantiates its module during init.
	genModule = "0.wao.local/gen"
	rtModule  = "github.com/moriyoshi/wao/rt"
	stampFile = "stamp"
)

// valueFlags are go flags taking a value in the next argument when written
// without an equals sign.
var valueFlags = map[string]bool{
	"o": true, "tags": true, "ldflags": true, "gcflags": true, "asmflags": true, "gccgoflags": true,
	"mod": true, "p": true, "C": true, "pgo": true, "toolexec": true, "buildmode": true,
	"installsuffix": true, "pkgdir": true, "buildvcs": true, "compiler": true, "covermode": true, "coverpkg": true,
	"run": true, "skip": true, "count": true, "timeout": true, "bench": true, "benchtime": true, "parallel": true,
	"cpu": true, "coverprofile": true, "memprofile": true, "memprofilerate": true, "cpuprofile": true, "blockprofile": true,
	"blockprofilerate": true, "mutexprofile": true, "mutexprofilefraction": true, "exec": true, "vet": true,
	"fuzz": true, "fuzztime": true, "fuzzminimizetime": true, "shuffle": true, "outputdir": true, "trace": true, "json": false,
}

type goArgs struct {
	tags     string
	mod      string
	packages []string
}

func parseGoArgs(args []string) (*goArgs, error) {
	parsed := &goArgs{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-args" || arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			parsed.packages = append(parsed.packages, arg)
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if name == "modfile" || name == "overlay" {
			return nil, fmt.Errorf("wao manages -%s itself", name)
		}
		if valueFlags[name] && !hasValue {
			i++
			if i == len(args) {
				return nil, fmt.Errorf("flag -%s needs a value", name)
			}
			value = args[i]
		}
		switch name {
		case "tags":
			parsed.tags = value
		case "mod":
			parsed.mod = value
		}
	}
	return parsed, nil
}

func goOutput(args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

type listedPackage struct {
	ImportPath        string
	Name              string
	Dir               string
	Standard          bool
	IgnoredOtherFiles []string
	Deps              []string
	Match             []string
}

// packedModule is one packed Wasm module.
type packedModule struct {
	id     string
	source string
	module []byte
}

// rootPackage is a package named on the command line and the modules its
// program links.
type rootPackage struct {
	dir, name string
	ids       []string
}

// basePath strips the decoration go list gives test variants.
func basePath(importPath string) string {
	path, _, _ := strings.Cut(importPath, " [")
	return path
}

// listBuild finds the packed modules in the build and the root packages that
// link them. The linking import goes in the roots because Go refuses overlays
// beneath the module cache, where dependencies usually live.
func listBuild(command string, parsed *goArgs) ([]packedModule, []rootPackage, error) {
	args := []string{"list", "-deps", "-e", "-json=ImportPath,Name,Dir,Standard,IgnoredOtherFiles,Deps,Match"}
	if command == "test" {
		args = append(args, "-test")
	}
	if parsed.tags != "" {
		args = append(args, "-tags", parsed.tags)
	}
	if parsed.mod != "" {
		args = append(args, "-mod", parsed.mod)
	}
	packages := parsed.packages
	if len(packages) == 0 {
		packages = []string{"."}
	}
	if command == "run" {
		// go run takes one package, then the program's arguments.
		packages = packages[:1]
	}
	for _, p := range packages {
		if strings.HasSuffix(p, ".go") {
			return nil, nil, fmt.Errorf("name a package instead of the file %s", p)
		}
	}
	args = append(args, packages...)
	cmd := exec.Command("go", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, nil, fmt.Errorf("go list: %v\n%s", err, stderr.String())
	}
	listed := map[string]*listedPackage{}
	var order []*listedPackage
	decoder := json.NewDecoder(bytes.NewReader(out))
	for {
		p := &listedPackage{}
		if err := decoder.Decode(p); err == io.EOF {
			break
		} else if err != nil {
			return nil, nil, err
		}
		listed[p.ImportPath] = p
		order = append(order, p)
	}

	moduleOf := map[string][]string{} // import path to module ids
	modules := map[string]packedModule{}
	for _, p := range order {
		if p.Standard || p.Dir == "" {
			continue
		}
		for _, file := range p.IgnoredOtherFiles {
			if !strings.HasSuffix(file, container.Suffix) {
				continue
			}
			path := filepath.Join(p.Dir, file)
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, nil, err
			}
			module, err := container.Extract(data)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", path, err)
			}
			id := gen.ModuleID(module)
			moduleOf[basePath(p.ImportPath)] = append(moduleOf[basePath(p.ImportPath)], id)
			modules[id] = packedModule{id: id, source: path, module: module}
		}
	}

	cache, err := goOutput("env", "GOMODCACHE")
	if err != nil {
		return nil, nil, err
	}
	var roots []rootPackage
	for _, p := range order {
		if len(p.Match) == 0 || p.Dir == "" || p.Name == "" {
			continue
		}
		deps := append([]string{p.ImportPath}, p.Deps...)
		if test := listed[p.ImportPath+".test"]; test != nil {
			deps = append(deps, test.Deps...)
		}
		wanted := map[string]bool{}
		for _, dep := range deps {
			for _, id := range moduleOf[basePath(dep)] {
				wanted[id] = true
			}
		}
		if len(wanted) == 0 {
			continue
		}
		if strings.HasPrefix(p.Dir, cache+string(filepath.Separator)) {
			return nil, nil, fmt.Errorf("package %s is in the module cache; build it from a module that depends on it", p.ImportPath)
		}
		ids := make([]string, 0, len(wanted))
		for id := range wanted {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		roots = append(roots, rootPackage{dir: p.Dir, name: p.Name, ids: ids})
	}
	return sorted(modules), roots, nil
}

func sorted(modules map[string]packedModule) []packedModule {
	list := make([]packedModule, 0, len(modules))
	for _, m := range modules {
		list = append(list, m)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].id < list[j].id })
	return list
}

// toolStamp changes whenever wao itself or its options do, so a rebuilt
// compiler never reuses objects from an older one.
func toolStamp() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(self)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func compileCached(m packedModule, dir, stamp string, opt lower.Options) error {
	path := filepath.Join(dir, stampFile+"_"+opt.Arch)
	if existing, err := os.ReadFile(path); err == nil && string(existing) == stamp {
		return nil
	}
	if err := compileTo(m.module, dir, opt); err != nil {
		return fmt.Errorf("%s: %w", m.source, err)
	}
	return os.WriteFile(path, []byte(stamp), 0o644)
}

// writeModules writes the generated module's go.mod and the alternate go.mod
// and go.sum that bring it into the build.
func writeModules(root, gomod string) error {
	listed, err := goOutput("list", "-m", "-f", "{{.Version}}", rtModule)
	if err != nil {
		return fmt.Errorf("the build must depend on %s, which the file written by wao pack imports: %w", rtModule, err)
	}
	if listed == "" {
		listed = "v0.0.0"
	}
	work := filepath.Join(root, workDir)
	// No newer than rt's own directive, which every consumer already meets;
	// a newer one would make Go demand an update to the go.mod.
	generated := fmt.Sprintf("module %s\n\ngo 1.24\n\nrequire %s %s\n", genModule, rtModule, listed)
	if err := os.WriteFile(filepath.Join(work, "gen", "go.mod"), []byte(generated), 0o644); err != nil {
		return err
	}
	original, err := os.ReadFile(gomod)
	if err != nil {
		return err
	}
	// Relative replacements stay relative to the module root under -modfile.
	alternate := fmt.Sprintf("%s\nrequire %s v0.0.0\n\nreplace %s => ./%s/gen\n", original, genModule, genModule, workDir)
	if err := os.WriteFile(filepath.Join(work, "go.mod"), []byte(alternate), 0o644); err != nil {
		return err
	}
	sum, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.WriteFile(filepath.Join(work, "go.sum"), sum, 0o644)
}

// writeOverlay adds blank imports of the generated packages to each root
// package, without changing the package's own files.
func writeOverlay(root string, roots []rootPackage) (string, error) {
	work := filepath.Join(root, workDir)
	sources := filepath.Join(work, "overlay")
	if err := os.RemoveAll(sources); err != nil {
		return "", err
	}
	if err := os.MkdirAll(sources, 0o755); err != nil {
		return "", err
	}
	replace := map[string]string{}
	for i, r := range roots {
		var text strings.Builder
		fmt.Fprintf(&text, "package %s\n\n", r.name)
		for _, id := range r.ids {
			fmt.Fprintf(&text, "import _ %q\n", genModule+"/"+gen.PackageName(id))
		}
		source := filepath.Join(sources, fmt.Sprintf("%d.go", i))
		if err := os.WriteFile(source, []byte(text.String()), 0o644); err != nil {
			return "", err
		}
		replace[filepath.Join(r.dir, "zz_wao_link.go")] = source
	}
	encoded, err := json.MarshalIndent(map[string]any{"Replace": replace}, "", "\t")
	if err != nil {
		return "", err
	}
	path := filepath.Join(work, "overlay.json")
	return path, os.WriteFile(path, encoded, 0o644)
}

// checkTarget reports whether wao can compile for a Go target. nyanjit emits
// code for any of wao's architectures from any host.
func checkTarget(goos, goarch string) error {
	if goos != "linux" || !slices.Contains(lower.Arches, goarch) {
		return fmt.Errorf("wao compiles for linux/amd64 and linux/arm64, not %s/%s", goos, goarch)
	}
	return nil
}

// goTarget points opt at the Go command's target: its architecture and the
// CPU level the Go code assumes, so the module code runs wherever the Go code
// does rather than only on CPUs like the one wao runs on.
func goTarget(opt *lower.Options) error {
	goVersion, err := goOutput("env", "GOVERSION")
	if err != nil {
		return err
	}
	if err := checkGoVersion(goVersion); err != nil {
		return err
	}
	goos, err := goOutput("env", "GOOS")
	if err != nil {
		return err
	}
	goarch, err := goOutput("env", "GOARCH")
	if err != nil {
		return err
	}
	if err := checkTarget(goos, goarch); err != nil {
		return err
	}
	opt.Arch = goarch
	switch goarch {
	case "amd64":
		level, err := goOutput("env", "GOAMD64")
		if err != nil {
			return err
		}
		opt.CPU, err = amd64CPU(level)
		return err
	case "arm64":
		level, err := goOutput("env", "GOARM64")
		if err != nil {
			return err
		}
		opt.CPU, err = arm64CPU(level)
		return err
	}
	return nil
}

// fixedGo gives, by Go release, the first toolchain with the November 2026
// linker-input fixes. wao builds link .syso files and run the go command over
// every dependency, so an older toolchain would let a dependency's cgo flags,
// linker inputs or .syso files run code at build time (CVE-2026-97033 to
// CVE-2026-97043; the fixed versions are go1.26.11 and go1.27.4).
var fixedGo = map[string]string{"go1.26": "go1.26.11", "go1.27": "go1.27.4"}

// checkGoVersion refuses a go command without those fixes: a release before
// go1.26, or one of go1.26 and go1.27 before its fixed version. Later
// releases, and development builds, have them.
func checkGoVersion(v string) error {
	if !version.IsValid(v) {
		// A development build ("devel go1.28-..."), which tracks the fixes.
		return nil
	}
	lang := version.Lang(v)
	fixed, ok := fixedGo[lang]
	switch {
	case version.Compare(lang, "go1.26") < 0:
		return fmt.Errorf("go1.26.11, go1.27.4 or later is required for their linker-input security fixes; this go command is %s", v)
	case ok && version.Compare(v, fixed) < 0:
		return fmt.Errorf("%s or later is required: %s lacks its linker-input security fixes (CVE-2026-97033 to CVE-2026-97043)", fixed, v)
	}
	return nil
}

// amd64CPU maps a GOAMD64 level to the matching x86-64 level.
func amd64CPU(level string) (abi.CPUProfile, error) {
	switch level {
	case "", "v1":
		return abi.CPUProfile{Level: "x86-64-v1"}, nil
	case "v2", "v3", "v4":
		return abi.CPUProfile{Level: "x86-64-" + level}, nil
	}
	return abi.CPUProfile{}, fmt.Errorf("unknown GOAMD64 level %q", level)
}

// arm64CPU maps a GOARM64 setting, v8.N or v9.N with optional ,lse and
// ,crypto, to the extensions it lets Go assume. LSE is mandatory from v8.1.
func arm64CPU(setting string) (abi.CPUProfile, error) {
	cpu := abi.CPUProfile{Level: "armv8.0-a"}
	version, options, hasOptions := strings.Cut(setting, ",")
	if version == "" && !hasOptions {
		version = "v8.0"
	}
	var major, minor int
	if n, err := fmt.Sscanf(version, "v%d.%d", &major, &minor); err != nil || n != 2 || fmt.Sprintf("v%d.%d", major, minor) != version ||
		(major != 8 || minor > 9) && (major != 9 || minor > 5) {
		return abi.CPUProfile{}, fmt.Errorf("unknown GOARM64 setting %q", setting)
	}
	lse := major > 8 || minor >= 1
	for _, option := range strings.Split(options, ",") {
		switch {
		case option == "" && !hasOptions:
		case option == "lse":
			lse = true
		case option == "crypto":
			cpu.Extensions = append(cpu.Extensions, "pmull")
		default:
			return abi.CPUProfile{}, fmt.Errorf("unknown GOARM64 setting %q", setting)
		}
	}
	if lse {
		cpu.Extensions = append(cpu.Extensions, "lse")
	}
	return cpu, nil
}

// cpuStamp names a CPU profile in a build stamp.
func cpuStamp(cpu abi.CPUProfile) string {
	return strings.Join(append([]string{"cpu=" + cpu.Level}, cpu.Extensions...), "+")
}

// wao's own flags, which must come before the go flags.
const noBoundsFlag = "unsafe-no-bounds-check"

func goCommand(command string, args []string) error {
	var opt lower.Options
	for len(args) != 0 && strings.TrimLeft(args[0], "-") == noBoundsFlag && strings.HasPrefix(args[0], "-") {
		opt.NoBoundsCheck = true
		args = args[1:]
	}
	parsed, err := parseGoArgs(args)
	if err != nil {
		return err
	}
	if err := goTarget(&opt); err != nil {
		return err
	}
	gomod, err := goOutput("env", "GOMOD")
	if err != nil {
		return err
	}
	if gomod == "" || gomod == os.DevNull {
		return errors.New("wao build needs a Go module")
	}
	if work, _ := goOutput("env", "GOWORK"); work != "" && work != "off" {
		return errors.New("wao build needs -modfile, which Go workspaces do not allow; set GOWORK=off")
	}
	root := filepath.Dir(gomod)
	modules, roots, err := listBuild(command, parsed)
	if err != nil {
		return err
	}
	goArguments := []string{command}
	if len(modules) != 0 {
		stamp, err := toolStamp()
		if err != nil {
			return err
		}
		stamp += " " + cpuStamp(opt.CPU)
		if opt.NoBoundsCheck {
			stamp += " " + noBoundsFlag
		}
		for _, m := range modules {
			if err := compileCached(m, filepath.Join(root, workDir, "gen", gen.PackageName(m.id)), stamp, opt); err != nil {
				return err
			}
		}
		if err := writeModules(root, gomod); err != nil {
			return err
		}
		overlay, err := writeOverlay(root, roots)
		if err != nil {
			return err
		}
		goArguments = append(goArguments, "-modfile="+filepath.Join(root, workDir, "go.mod"), "-overlay="+overlay)
	}
	goArguments = append(goArguments, args...)
	cmd := exec.Command("go", goArguments...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
