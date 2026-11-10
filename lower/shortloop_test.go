package lower

import (
	"bytes"
	"testing"
)

// TestShortLoops checks which counted loops are found to run few enough
// instructions to skip polling. Local 0 is the counter in each body.
func TestShortLoops(t *testing.T) {
	i32 := func(v int64) []byte { return append([]byte{0x41}, sleb(v)...) }
	set := func(l byte, v int64) []byte { return append(i32(v), 0x21, l) }
	// count ends a loop: local0 += step; br_if (local0 cmp limit).
	count := func(step, limit int64, cmp byte) []byte {
		b := append([]byte{0x20, 0}, i32(step)...)
		b = append(b, 0x6a, 0x22, 0)
		b = append(b, i32(limit)...)
		return append(b, cmp, 0x0d, 0)
	}
	loop := func(inside ...[]byte) []byte {
		return append(append([]byte{0x03, 0x40}, bytes.Join(inside, nil)...), 0x0b)
	}
	work := []byte{0x20, 1, 0x41, 1, 0x6a, 0x21, 1} // local1 += 1
	const ne, ltS, ltU = 0x47, 0x48, 0x49
	cases := []struct {
		name  string
		body  [][]byte
		short []bool // by preorder number
	}{
		{"ne from a known start", [][]byte{set(0, 0), loop(work, count(8, 4096, ne))}, []bool{true}},
		{"ne from an unknown start", [][]byte{loop(work, count(8, 4096, ne))}, []bool{false}},
		{"ne that steps over its limit", [][]byte{set(0, 1), loop(work, count(8, 4096, ne))}, []bool{false}},
		{"lt_u from any start", [][]byte{loop(work, count(1, 4096, ltU))}, []bool{true}},
		{"lt_u that could wrap", [][]byte{loop(work, count(16, -8, ltU))}, []bool{false}},
		{"lt_s from a known start", [][]byte{set(0, -100), loop(work, count(1, 100, ltS))}, []bool{true}},
		{"lt_s from an unknown start", [][]byte{loop(work, count(1, 100, ltS))}, []bool{false}},
		{"over the budget", [][]byte{set(0, 0), loop(work, count(1, 1<<20, ne))}, []bool{false}},
		{"counter set inside", [][]byte{set(0, 0), loop(set(0, 3), work, count(8, 4096, ne))}, []bool{false}},
		{"call inside", [][]byte{set(0, 0), loop([]byte{0x10, 0}, count(8, 4096, ne))}, []bool{false}},
		{"memory.fill inside", [][]byte{set(0, 0), loop([]byte{0x20, 1, 0x20, 1, 0x20, 1, 0xfc, 0x0b, 0}, count(8, 4096, ne))}, []bool{false}},
		{"second back edge", [][]byte{set(0, 0), loop([]byte{0x20, 1, 0x0d, 0}, count(8, 4096, ne))}, []bool{false}},
		{"exit branch", [][]byte{set(0, 0), []byte{0x02, 0x40}, loop([]byte{0x20, 1, 0x0d, 1}, count(8, 4096, ne)), []byte{0x0b}}, []bool{false, true}},
		{
			// The inner loop's counter is reset inside the outer loop.
			"nested, start set inside the outer loop",
			[][]byte{loop(set(0, 0), loop(work, count(8, 4096, ne)), []byte{0x20, 2, 0x0d, 0})},
			[]bool{false, true},
		},
		{
			// The outer loop changes the counter after the inner loop, so the
			// start before the outer loop does not hold on later rounds.
			"nested, start set before the outer loop",
			[][]byte{set(0, 0), loop(loop(work, count(8, 4096, ne)), set(0, 4), []byte{0x20, 2, 0x0d, 0})},
			[]bool{false, false},
		},
		{
			// A start known before an earlier loop that leaves it alone.
			"start kept past a loop",
			[][]byte{set(0, 0), set(3, 0), loop(work, []byte{0x20, 3, 0x41, 1, 0x6a, 0x22, 3, 0x41, 8, 0x47, 0x0d, 0}), loop(work, count(8, 4096, ne))},
			[]bool{true, true},
		},
		{
			// The start is set in only one arm of an if.
			"start set in one arm",
			[][]byte{[]byte{0x20, 2, 0x04, 0x40}, set(0, 0), []byte{0x0b}, loop(work, count(8, 4096, ne))},
			[]bool{false, false},
		},
		{
			// A branch to the end of a block skips the set.
			"start skipped by a branch",
			[][]byte{set(0, 1), []byte{0x02, 0x40, 0x20, 2, 0x0d, 0}, set(0, 0), []byte{0x0b}, loop(work, count(8, 4096, ne))},
			[]bool{false, false},
		},
	}
	first := []uint32{0, 1, 2, 3, 4}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := append(bytes.Join(c.body, nil), 0x0b)
			s, err := scanBody(body, first)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.short) != len(c.short) {
				t.Fatalf("%d constructs, want %d", len(s.short), len(c.short))
			}
			for i := range c.short {
				if s.short[i] != c.short[i] {
					t.Errorf("construct %d: short = %v, want %v", i, s.short[i], c.short[i])
				}
			}
		})
	}
}
