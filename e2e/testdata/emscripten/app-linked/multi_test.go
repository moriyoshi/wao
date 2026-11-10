package emtest

import (
	"strings"
	"testing"
)

func TestMultiObject(t *testing.T) {
	r := compare(t, instantiateMulti, "multi")
	out, err := r.module.Call("multi_exported", 5)
	if err != nil {
		t.Fatal(err)
	}
	if out[0] != 1005 {
		t.Errorf("multi_exported(5) = %d", out[0])
	}
	if _, err := r.module.Call("dead_code"); err == nil || !strings.Contains(err.Error(), "no exported function") {
		t.Errorf("an unreachable function was kept: %v", err)
	}
	if r.stderr != "" {
		t.Errorf("stderr = %q", r.stderr)
	}
}
