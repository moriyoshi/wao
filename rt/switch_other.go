//go:build !linux || !(arm64 || amd64)

package rt

// Compiled code runs only on linux/arm64 and linux/amd64. Elsewhere rt still
// builds, so programs fall back to whatever they do without native code.

const native = false

const regArgs = 0

func enter(*Exec) { panic(ErrUnsupportedPlatform) }

func exitAddr() uintptr { return 0 }

// The memory stubs get placeholders distinct from exitAddr, so that an
// interpreter can tell the calls apart.
func memoryCopyAddr() uintptr { return 1 }

func memoryFillAddr() uintptr { return 2 }

func hostFuncAddr() uintptr { return 0 }
