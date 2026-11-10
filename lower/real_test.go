package lower

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wao/wasm"
)

// TestCompileRealModules compiles the modules named by WAO_REAL_WASM, a
// colon-separated path list. Without it the test is skipped.
func TestCompileRealModules(t *testing.T) {
	list := os.Getenv("WAO_REAL_WASM")
	if list == "" {
		t.Skip("WAO_REAL_WASM not set")
	}
	for _, path := range strings.Split(list, ":") {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		m, err := wasm.Decode(data)
		if err == nil {
			err = m.Validate()
		}
		if err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		image, err := Compile(m, Options{survey: true})
		var unsupported *UnsupportedError
		switch {
		case errors.As(err, &unsupported):
			fmt.Printf("%s: deferred: %v (%v)\n", path, err, time.Since(begin))
		case err != nil:
			fmt.Printf("%s: FAILED after %v: %v\n", path, time.Since(begin), err)
			t.Errorf("%s: %v", path, err)
		default:
			fmt.Printf("%s: ok, %d functions, %d bytes wasm -> %d bytes text, %d baseline fallbacks, %d memory locals, %d guarded, %v\n", path, len(m.Funcs), len(data), len(image.Text), image.BaselineFallbacks, image.MemoryLocals, image.Guarded, time.Since(begin))
		}
	}
}
