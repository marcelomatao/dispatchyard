package sandbox

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"unsafe"

	"golang.org/x/sys/unix"
)

// What Landlock can deny, by the first version of its ABI that has it.
const (
	fsV1 = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_READ_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_REG |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM
	fsV2  = fsV1 | unix.LANDLOCK_ACCESS_FS_REFER
	fsV3  = fsV2 | unix.LANDLOCK_ACCESS_FS_TRUNCATE
	fsV5  = fsV3 | unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	netV4 = unix.LANDLOCK_ACCESS_NET_CONNECT_TCP | unix.LANDLOCK_ACCESS_NET_BIND_TCP
	// scopeV6 keeps the plugin from signalling, or reaching the abstract
	// unix sockets of, processes outside its sandbox, such as the broker.
	scopeV6 = unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET | unix.LANDLOCK_SCOPE_SIGNAL

	// fileRights are the rights a rule on a file, not a directory, may hold.
	fileRights = unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_IOCTL_DEV

	readExec = unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR | unix.LANDLOCK_ACCESS_FS_EXECUTE
	// ownDir is all a plugin may do in its own directory: read, run, and
	// make, write and remove files there, such as its socket. It makes
	// no device, fifo or link to elsewhere.
	ownDir = readExec | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE |
		unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR

	ruleNetPort = 2 // LANDLOCK_RULE_NET_PORT
)

// netPortAttr is struct landlock_net_port_attr.
type netPortAttr struct {
	allowedAccess uint64
	port          uint64
}

// ABI returns the version of Landlock's ABI the kernel has, or 0.
func ABI() int {
	v, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}
	return int(v)
}

// Restrict limits the calling thread, and every program it becomes, to
// r. It must run on a locked OS thread that then execs the plugin.
func Restrict(r Rules) error {
	abi := ABI()
	if abi < 1 {
		return ErrUnsupported
	}
	attr := unix.LandlockRulesetAttr{Handled_access_fs: fsV1}
	switch {
	case abi >= 5:
		attr.Handled_access_fs = fsV5
	case abi >= 3:
		attr.Handled_access_fs = fsV3
	case abi >= 2:
		attr.Handled_access_fs = fsV2
	}
	if abi >= 4 {
		attr.Handled_access_net = netV4
	}
	if abi >= 6 {
		attr.Scoped = scopeV6
	}
	fd, err := createRuleset(attr)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	if err := addPath(fd, r.Dir, ownDir&attr.Handled_access_fs, true); err != nil {
		return err
	}
	for _, p := range append(slices.Clone(System), r.Read...) {
		if err := addPath(fd, p, readExec&attr.Handled_access_fs, false); err != nil {
			return err
		}
	}
	if attr.Handled_access_net != 0 {
		for _, port := range append([]uint16{53}, r.TCP...) {
			rule := netPortAttr{allowedAccess: unix.LANDLOCK_ACCESS_NET_CONNECT_TCP, port: uint64(port)}
			if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(fd), ruleNetPort,
				uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 { //nolint:gosec // the struct the syscall takes
				return fmt.Errorf("sandbox: allow TCP port %d: %w", port, errno)
			}
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("sandbox: no new privileges: %w", err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(fd), 0, 0); errno != 0 {
		return fmt.Errorf("sandbox: restrict: %w", errno)
	}
	return nil
}

func createRuleset(attr unix.LandlockRulesetAttr) (int, error) {
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), //nolint:gosec // the struct the syscall takes
		unsafe.Sizeof(attr), 0)
	if errno != 0 {
		return -1, fmt.Errorf("sandbox: create the rules: %w", errno)
	}
	return int(fd), nil
}

// addPath lets the sandbox reach path with rights; a path that is not
// there is skipped, unless it must be.
func addPath(fd int, path string, rights uint64, must bool) error {
	f, err := os.OpenFile(path, unix.O_PATH|unix.O_CLOEXEC, 0) //nolint:gosec // a path the rules name, opened only to name it
	if errors.Is(err, os.ErrNotExist) && !must {
		return nil
	}
	if err != nil {
		return fmt.Errorf("sandbox: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("sandbox: %w", err)
	}
	if !info.IsDir() {
		rights &= fileRights
	}
	rule := unix.LandlockPathBeneathAttr{Allowed_access: rights, Parent_fd: int32(f.Fd())} //nolint:gosec // an fd fits
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(fd), unix.LANDLOCK_RULE_PATH_BENEATH,
		uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 { //nolint:gosec // the struct the syscall takes
		return fmt.Errorf("sandbox: allow %s: %w", path, errno)
	}
	return nil
}
