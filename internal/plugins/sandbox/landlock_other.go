//go:build !linux

package sandbox

// ABI returns 0: Landlock is Linux's.
func ABI() int { return 0 }

// Restrict cannot sandbox a plugin here.
func Restrict(Rules) error { return ErrUnsupported }
