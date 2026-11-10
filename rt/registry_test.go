package rt

import (
	"errors"
	"testing"
)

func TestUnsupportedPlatformIsNotCompiled(t *testing.T) {
	if !errors.Is(ErrUnsupportedPlatform, ErrNotCompiled) {
		t.Error("ErrUnsupportedPlatform does not match ErrNotCompiled")
	}
	if !native {
		if _, err := NewStore(1 << 16); !errors.Is(err, ErrNotCompiled) {
			t.Errorf("NewStore: %v", err)
		}
	}
}
