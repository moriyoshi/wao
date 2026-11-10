package lower

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/moriyoshi/nyanjit/compile"
	"github.com/moriyoshi/wao/wasm"
)

// TestCrossCompile compiles every module of the spec and tail-call suites
// for each architecture other than the host's, in both tiers. The code cannot
// run here, so this checks only that nyanjit encodes all of it; the e2e suite
// runs cross-compiled code under an emulator.
func TestCrossCompile(t *testing.T) {
	for _, arch := range Arches {
		if arch == runtime.GOARCH {
			continue
		}
		for _, tier := range []compile.Tier{compile.TierOptimized, compile.TierBaseline} {
			opt := Options{Arch: arch, Tier: tier}
			compiled := 0
			for _, suite := range []string{"v2", "tail-call"} {
				for _, path := range specScripts(t, suite) {
					var script specScript
					raw, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(raw, &script); err != nil {
						t.Fatalf("%s: %v", path, err)
					}
					for _, c := range script.Commands {
						if c.Type != "module" {
							continue
						}
						data, err := os.ReadFile(filepath.Join(filepath.Dir(path), c.Filename))
						if err != nil {
							t.Fatal(err)
						}
						m, err := wasm.Decode(data)
						if err != nil {
							t.Fatal(err)
						}
						if err := m.Validate(); err != nil {
							t.Fatal(err)
						}
						image, err := Compile(m, opt)
						var unsupported *UnsupportedError
						if errors.As(err, &unsupported) {
							continue
						}
						if err != nil {
							t.Errorf("%s %v %s: %v", arch, tier, c.Filename, err)
							continue
						}
						if image.Arch != arch {
							t.Fatalf("image for %s, want %s", image.Arch, arch)
						}
						compiled++
					}
				}
			}
			t.Logf("%s tier %d: %d modules", arch, tier, compiled)
		}
	}
}
