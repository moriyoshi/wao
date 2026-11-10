package lower

import (
	"encoding/binary"
	"errors"
	"testing"

	"github.com/moriyoshi/wao/rt"
	"github.com/moriyoshi/wao/wasm"
)

func section(id byte, payload ...byte) []byte {
	return append([]byte{id, byte(len(payload))}, payload...)
}

// storeRun is a module whose function f stores 1 at 0, 2 at 65536, which is
// just out of bounds, then 3 at 4, with no branch between them.
func storeRun() []byte {
	body := []byte{
		0x00,                                     // no locals
		0x41, 0x00, 0x41, 0x01, 0x36, 0x02, 0x00, // i32.store [0] = 1
		0x41, 0x80, 0x80, 0x04, 0x41, 0x02, 0x36, 0x02, 0x00, // i32.store [65536] = 2
		0x41, 0x04, 0x41, 0x03, 0x36, 0x02, 0x00, // i32.store [4] = 3
		0x0b,
	}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, section(1, 1, 0x60, 0, 0)...)
	module = append(module, section(3, 1, 0)...)
	module = append(module, section(5, 1, 0, 1)...)
	module = append(module, section(7, 2, 1, 'f', 0, 0, 3, 'm', 'e', 'm', 2, 0)...)
	module = append(module, section(10, append([]byte{1, byte(len(body))}, body...)...)...)
	return module
}

// TestGuardedPartialEffects checks that a guarded run keeps the stores before
// the faulting one and drops those after it, as checking each one does.
func TestGuardedPartialEffects(t *testing.T) {
	m, err := wasm.Decode(storeRun())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, opt := range map[string]Options{"checked": {}, "guarded": {guarded: true}} {
		t.Run(name, func(t *testing.T) {
			image, err := Compile(m, opt)
			if err != nil {
				t.Fatal(err)
			}
			w := newWorld(t, "", opt)
			in, err := w.store.Instantiate(image.Desc, mapCode(t, image.Text), w)
			if err != nil {
				t.Fatal(err)
			}
			var trap *rt.TrapError
			if _, err := in.Invoke("f", nil); !errors.As(err, &trap) || trap.Code != rt.TrapMemoryOutOfBounds {
				t.Fatalf("err = %v", err)
			}
			memory, _ := in.ExportedMemory("mem")
			b := memory.Bytes()
			if got := [2]uint32{binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:])}; got != [2]uint32{1, 0} {
				t.Errorf("memory after the trap = %v, want [1 0]", got)
			}
		})
	}
}
