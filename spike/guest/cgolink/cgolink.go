// Package cgolink makes any binary importing it a real cgo binary, which
// changes how signal handlers recover g and forces external linking. It is
// separate because a package using cgo may not contain Go assembly.
package cgolink

// static int wao_cgo_marker(void) { return 1; }
import "C"

// Marker keeps the C object linked.
func Marker() int { return int(C.wao_cgo_marker()) }
