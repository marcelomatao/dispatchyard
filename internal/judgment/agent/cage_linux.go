//go:build linux && (amd64 || arm64)

package agent

import (
	"fmt"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Supported says whether this system has the cage.
const Supported = true

// Enter puts this process, every thread of it, in its cage, for good: from
// then on the kernel lets it read, write and close what it has open, manage
// its own memory and threads, tell the time and end. It opens no file,
// makes no connection of any kind, starts no program and signals no other
// process. A call it may not make fails with EPERM.
func Enter() error {
	prog := program(uint32(os.Getpid())) //nolint:gosec // a pid is positive
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("agent: enter the cage: %w", err)
	}
	fprog := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]} //nolint:gosec // a few hundred instructions
	// TSYNC holds every thread there is, and those they start, to it.
	if r, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC,
		uintptr(unsafe.Pointer(&fprog))); errno != 0 || r != 0 { //nolint:gosec // as seccomp(2) takes it
		return fmt.Errorf("agent: enter the cage: %w (thread %d)", errno, r)
	}
	return nil
}

// allowed are the system calls that need no look at their arguments.
var allowed = append([]uint32{
	unix.SYS_READ, unix.SYS_WRITE, unix.SYS_CLOSE,
	unix.SYS_MUNMAP, unix.SYS_MADVISE, unix.SYS_BRK, unix.SYS_FUTEX,
	unix.SYS_NANOSLEEP, unix.SYS_CLOCK_NANOSLEEP, unix.SYS_CLOCK_GETTIME, unix.SYS_GETTIMEOFDAY, unix.SYS_GETRANDOM,
	unix.SYS_RT_SIGACTION, unix.SYS_RT_SIGPROCMASK, unix.SYS_RT_SIGRETURN, unix.SYS_SIGALTSTACK, unix.SYS_RESTART_SYSCALL,
	unix.SYS_GETTID, unix.SYS_GETPID, unix.SYS_SCHED_YIELD, unix.SYS_SCHED_GETAFFINITY, unix.SYS_SET_ROBUST_LIST, unix.SYS_RSEQ,
	unix.SYS_EPOLL_CREATE1, unix.SYS_EPOLL_CTL, unix.SYS_EPOLL_PWAIT, unix.SYS_EVENTFD2,
	unix.SYS_EXIT, unix.SYS_EXIT_GROUP,
}, allowedHere...)

// Where the filter finds things in struct seccomp_data. Both machines are
// little-endian, so an argument's low half comes first.
const (
	offNr   = 0
	offArch = 4
	offArgs = 16
)

const (
	yes        = unix.SECCOMP_RET_ALLOW
	no         = unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)
	noSuchCall = unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)
)

// program is the filter, for the process pid.
func program(pid uint32) []unix.SockFilter {
	load := func(off uint32) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: off}
	}
	ret := func(v uint32) unix.SockFilter { return unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: v} }
	// jump skips t instructions when the test holds, and f when not.
	jump := func(test uint16, k uint32, t, f uint8) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_K | test, Jt: t, Jf: f, K: k}
	}
	arg := func(i uint32) uint32 { return offArgs + 8*i }
	p := []unix.SockFilter{
		load(offArch), jump(unix.BPF_JEQ, auditArch, 1, 0), ret(unix.SECCOMP_RET_KILL_PROCESS),
		load(offNr),
	}
	for _, nr := range allowed {
		p = append(p, jump(unix.BPF_JEQ, nr, 0, 1), ret(yes))
	}
	// only allows call nr when, of its argument i, the test holds or not.
	only := func(nr, i uint32, test uint16, k uint32, holds bool) {
		t, f := uint8(0), uint8(1)
		if !holds {
			t, f = 1, 0
		}
		p = append(p, jump(unix.BPF_JEQ, nr, 0, 4), load(arg(i)), jump(test, k, t, f), ret(yes), ret(no))
	}
	// A new thread, never a new process; memory, never to run as code; a
	// signal to itself, never to another; how a file it has open is open,
	// which Go asks, and no other fcntl.
	only(unix.SYS_CLONE, 0, unix.BPF_JSET, unix.CLONE_THREAD, true)
	only(unix.SYS_MMAP, 2, unix.BPF_JSET, unix.PROT_EXEC, false)
	only(unix.SYS_MPROTECT, 2, unix.BPF_JSET, unix.PROT_EXEC, false)
	only(unix.SYS_TGKILL, 0, unix.BPF_JEQ, pid, true)
	only(unix.SYS_FCNTL, 1, unix.BPF_JEQ, unix.F_GETFL, true)
	// clone3 keeps its flags where a filter can't look. The C library, where
	// it is linked, uses clone when the kernel says there is no clone3.
	p = append(p, jump(unix.BPF_JEQ, unix.SYS_CLONE3, 0, 1), ret(noSuchCall))
	return append(p, ret(no))
}
