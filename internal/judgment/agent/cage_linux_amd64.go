package agent

import "golang.org/x/sys/unix"

const auditArch = unix.AUDIT_ARCH_X86_64

// allowedHere are the calls that only this machine has.
var allowedHere = []uint32{unix.SYS_EPOLL_WAIT}
