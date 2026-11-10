//go:build !linux || !(arm64 || amd64)

package rt

func addFaultRange(lo, hi, exec uintptr) (int, error) { return -1, nil }

func removeFaultRange(int) {}
