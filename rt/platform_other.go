//go:build !linux

package rt

func reserve(uint64) ([]byte, error) { return nil, ErrUnsupportedPlatform }
func mapStack(int) ([]byte, error)   { return nil, ErrUnsupportedPlatform }
func commit([]byte) error            { return ErrUnsupportedPlatform }
func protectNone([]byte) error       { return ErrUnsupportedPlatform }
func unmap([]byte) error             { return ErrUnsupportedPlatform }
