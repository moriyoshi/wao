package emtest

import (
	"errors"
	"os"
	"testing"

	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/rt/emscripten"
)

// TestNotCompiled runs under plain go test, without wao.
func TestNotCompiled(t *testing.T) {
	if os.Getenv("WAO_PLAIN") == "" {
		t.Skip("only meaningful in a build without wao")
	}
	store, err := rt.NewStore(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := instantiateHello(store, &emscripten.Config{}); !errors.Is(err, rt.ErrNotCompiled) {
		t.Errorf("err = %v", err)
	}
}
