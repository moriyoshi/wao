package rt

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"
)

// ErrUnsupportedPlatform means native code cannot run on this platform. It
// matches ErrNotCompiled, so code that falls back without native code does so
// here too.
var ErrUnsupportedPlatform error = platformError{}

type platformError struct{}

func (platformError) Error() string {
	return "wao: compiled Wasm runs only on linux/amd64 and linux/arm64"
}

func (platformError) Is(target error) bool { return target == ErrNotCompiled }

// ErrNotCompiled means no native code for a module was linked into the program.
var ErrNotCompiled = errors.New("wao: module was not compiled to native code; build with `wao build`")

type compiled struct {
	base func() uintptr
	once sync.Once
	addr uintptr
	desc *ModuleDesc
	err  error
}

var registry = struct {
	sync.Mutex
	modules map[string]*compiled
}{modules: map[string]*compiled{}}

// Register records a linked module. Generated code calls it from init. id is
// the hash of the module's Wasm, and base returns the image's address.
func Register(id string, base func() uintptr) {
	registry.Lock()
	defer registry.Unlock()
	registry.modules[id] = &compiled{base: base}
}

// load finds the description the object carries after its code. The image
// starts with a stub and the offset of the data, which holds its length first.
func (c *compiled) load() {
	c.addr = c.base()
	offset := *(*uint64)(unsafe.Pointer(c.addr + 8))
	data := c.addr + uintptr(offset)
	length := *(*uint64)(unsafe.Pointer(data))
	c.desc, c.err = UnmarshalDesc(unsafe.Slice((*byte)(unsafe.Pointer(data+8)), length))
}

// Compiled returns the linked module identified by id and its code's address.
func Compiled(id string) (*ModuleDesc, uintptr, error) {
	registry.Lock()
	c := registry.modules[id]
	registry.Unlock()
	if c == nil {
		return nil, 0, fmt.Errorf("%w (module %s)", ErrNotCompiled, id)
	}
	c.once.Do(c.load)
	if c.err != nil {
		return nil, 0, c.err
	}
	return c.desc, c.addr, nil
}

// InstantiateCompiled instantiates the linked module identified by id.
func InstantiateCompiled(s *Store, id string, imports Imports) (*Instance, error) {
	desc, addr, err := Compiled(id)
	if err != nil {
		return nil, err
	}
	return s.Instantiate(desc, addr, imports)
}
