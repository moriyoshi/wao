package lower

import (
	"testing"

	"github.com/moriyoshi/wao/wasm"
)

// pointerWalk is a module whose sum(p, n) adds the n words from p by
// stepping p. It reads p once before the loop, so a loop that wrongly took
// p's value from before the loop would read one word n times.
func pointerWalk() []byte {
	body := []byte{
		0x01, 0x01, 0x7f, // one i32 local: the sum
		0x20, 0x00, 0x28, 0x02, 0x00, 0x1a, // drop (load p)
		0x03, 0x40,
		0x20, 0x02, 0x20, 0x00, 0x28, 0x02, 0x00, 0x6a, 0x21, 0x02, // sum += load p
		0x20, 0x00, 0x41, 0x04, 0x6a, 0x21, 0x00, // p += 4
		0x20, 0x01, 0x41, 0x01, 0x6b, 0x22, 0x01, 0x0d, 0x00, // br_if (n -= 1) != 0
		0x0b,
		0x20, 0x02, 0x0b,
	}
	module := []byte("\x00asm\x01\x00\x00\x00")
	module = append(module, section(1, 1, 0x60, 2, 0x7f, 0x7f, 1, 0x7f)...)
	module = append(module, section(3, 1, 0)...)
	module = append(module, section(5, 1, 0, 1)...)
	module = append(module, section(7, 1, 3, 's', 'u', 'm', 0, 0)...)
	module = append(module, section(10, append([]byte{1, byte(len(body))}, body...)...)...)
	data := []byte{1, 0, 0x41, 0x00, 0x0b, 16, 1, 0, 0, 0, 2, 0, 0, 0, 3, 0, 0, 0, 4, 0, 0, 0}
	return append(module, section(11, data...)...)
}

// TestFactsDoNotCrossLoopHeads checks that what lowering knows about a
// local's value before a loop is not used inside it.
func TestFactsDoNotCrossLoopHeads(t *testing.T) {
	m, err := wasm.Decode(pointerWalk())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, opt := range map[string]Options{"vars": {}, "ssa": {ssaLocals: true}, "memory": {demote: 1}} {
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
			got, err := in.Invoke("sum", []uint64{0, 4})
			if err != nil {
				t.Fatal(err)
			}
			if got[0] != 10 {
				t.Errorf("sum = %d, want 10", got[0])
			}
		})
	}
}
