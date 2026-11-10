package lower

import "github.com/moriyoshi/wao/wasm"

// Liveness of locals at each construct's join, so a join takes parameters
// only for the locals it needs: those assigned inside the construct and read
// on some path after the join before being written. Compilers reuse a Wasm
// local for many short-lived values, and passing the dead ones around a loop
// costs registers and spills on every iteration.

// lnode is an instruction that matters to liveness. Constructs hold their
// bodies; everything that neither touches a local nor transfers control is
// left out.
type lnode struct {
	op     wasm.Opcode
	index  uint32
	labels []uint32
	ord    int // construct preorder number
	body   []lnode
	alt    []lnode
	hasAlt bool
}

type bitset []uint64

func newBitset(n int) bitset { return make(bitset, (n+63)/64) }

func (b bitset) has(i uint32) bool { return b[i/64]&(1<<(i%64)) != 0 }
func (b bitset) add(i uint32)      { b[i/64] |= 1 << (i % 64) }
func (b bitset) remove(i uint32)   { b[i/64] &^= 1 << (i % 64) }
func (b bitset) copy() bitset      { return append(bitset(nil), b...) }

func (b bitset) union(o bitset) {
	for i := range b {
		b[i] |= o[i]
	}
}

func (b bitset) equal(o bitset) bool {
	for i := range b {
		if b[i] != o[i] {
			return false
		}
	}
	return true
}

// parseLiveness builds the tree of a function body, with local i as words
// first[i] to first[i+1].
func parseLiveness(body []byte, first []uint32) ([]lnode, int, error) {
	ops := wasm.NewOpReader(body)
	var in wasm.Instr
	type open struct {
		node *lnode
		seq  []lnode
	}
	var stack []open
	var seq []lnode
	constructs := 0
	for !ops.Done() {
		if err := ops.Next(&in); err != nil {
			return nil, 0, err
		}
		switch in.Op {
		case wasm.OpBlock, wasm.OpLoop, wasm.OpIf:
			stack = append(stack, open{node: &lnode{op: in.Op, ord: constructs}, seq: seq})
			constructs++
			seq = nil
		case wasm.OpElse:
			top := &stack[len(stack)-1]
			top.node.body, top.node.hasAlt = seq, true
			seq = nil
		case wasm.OpEnd:
			if len(stack) == 0 {
				continue
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if top.node.hasAlt {
				top.node.alt = seq
			} else {
				top.node.body = seq
			}
			seq = append(top.seq, *top.node)
		case wasm.OpLocalGet, wasm.OpLocalSet, wasm.OpLocalTee:
			for w := first[in.Index]; w < first[in.Index+1]; w++ {
				seq = append(seq, lnode{op: in.Op, index: w})
			}
		case wasm.OpBr, wasm.OpBrIf:
			seq = append(seq, lnode{op: in.Op, index: in.Index})
		case wasm.OpBrTable:
			seq = append(seq, lnode{op: in.Op, labels: append(append([]uint32(nil), in.Labels...), in.Default)})
		case wasm.OpReturn, wasm.OpUnreachable, wasm.OpReturnCall, wasm.OpReturnCallIndirect:
			seq = append(seq, lnode{op: in.Op})
		}
	}
	return seq, constructs, nil
}

type liveness struct {
	locals int
	// join holds, by construct preorder number, the locals live at its join:
	// after its end for block and if, and at its head for loop.
	join []bitset
	// labels holds the live sets of the enclosing labels, innermost last.
	labels []bitset
	// heads holds each loop's last live set at its head.
	heads []bitset
}

// before returns the locals live before seq, given those live after it.
func (l *liveness) before(seq []lnode, after bitset) bitset {
	live := after.copy()
	for i := len(seq) - 1; i >= 0; i-- {
		n := &seq[i]
		switch n.op {
		case wasm.OpLocalGet:
			live.add(n.index)
		case wasm.OpLocalSet, wasm.OpLocalTee:
			live.remove(n.index)
		case wasm.OpBr:
			live = l.label(n.index).copy()
		case wasm.OpBrIf:
			live.union(l.label(n.index))
		case wasm.OpBrTable:
			live = newBitset(l.locals)
			for _, depth := range n.labels {
				live.union(l.label(depth))
			}
		case wasm.OpReturn, wasm.OpUnreachable, wasm.OpReturnCall, wasm.OpReturnCallIndirect:
			live = newBitset(l.locals)
		case wasm.OpBlock:
			l.join[n.ord] = live.copy()
			l.labels = append(l.labels, live)
			live = l.before(n.body, live)
			l.labels = l.labels[:len(l.labels)-1]
		case wasm.OpIf:
			l.join[n.ord] = live.copy()
			l.labels = append(l.labels, live)
			then := l.before(n.body, live)
			otherwise := live
			if n.hasAlt {
				otherwise = l.before(n.alt, live)
			}
			l.labels = l.labels[:len(l.labels)-1]
			live = then.copy()
			live.union(otherwise)
		case wasm.OpLoop:
			// The head's live set is a fixed point: a branch back to the
			// head makes what is live there live at the branch. Live sets
			// only grow as an enclosing loop iterates, so the last result
			// is a safe start and nested loops do not multiply the work.
			head := l.heads[n.ord]
			if head == nil {
				head = newBitset(l.locals)
			}
			for {
				l.labels = append(l.labels, head)
				next := l.before(n.body, live)
				l.labels = l.labels[:len(l.labels)-1]
				next.union(head)
				if next.equal(head) {
					break
				}
				head = next
			}
			l.join[n.ord] = head.copy()
			l.heads[n.ord] = head
			live = head.copy()
		}
	}
	return live
}

func (l *liveness) label(depth uint32) bitset {
	if int(depth) >= len(l.labels) {
		// The function's own label: its results come from the stack.
		return newBitset(l.locals)
	}
	return l.labels[len(l.labels)-1-int(depth)]
}

// liveAtJoins computes, for each construct, the local words live at its join.
func liveAtJoins(body []byte, first []uint32) ([]bitset, error) {
	locals := int(first[len(first)-1])
	tree, constructs, err := parseLiveness(body, first)
	if err != nil {
		return nil, err
	}
	l := &liveness{locals: locals, join: make([]bitset, constructs), heads: make([]bitset, constructs)}
	l.before(tree, newBitset(locals))
	return l.join, nil
}
