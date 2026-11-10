//go:build linux && (arm64 || amd64)

package rt

import "syscall"

// Guest code does not poll for preemption: the runtime's preemption signal
// stops it wherever it is (see preempt_arm64.s).

var (
	// goPreempt and goTrap are the SIGURG and SIGTRAP handlers that
	// preemptHandler and resumeHandler pass other signals to.
	goPreempt uintptr
	goTrap    uintptr
)

func preemptHandlerAddr() uintptr
func resumeHandlerAddr() uintptr

// installPreemptHandlers puts preemptHandler in front of the runtime's
// SIGURG handler and resumeHandler in front of its SIGTRAP handler.
func installPreemptHandlers() error {
	if err := chainHandler(syscall.SIGTRAP, resumeHandlerAddr(), &goTrap); err != nil {
		return err
	}
	return chainHandler(syscall.SIGURG, preemptHandlerAddr(), &goPreempt)
}
