package policy

import "syscall"

// maxCPU, in seconds, is what a call's process may use of the processor.
const maxCPU = 3

// limit has the system end this process once it uses more than it may.
func limit() error {
	for r, most := range map[int]uint64{syscall.RLIMIT_DATA: maxData, syscall.RLIMIT_CPU: maxCPU} {
		// Past the first number the process gets SIGXCPU, past the second
		// SIGKILL, which would look like someone else's.
		if err := syscall.Setrlimit(r, &syscall.Rlimit{Cur: most, Max: most + 1}); err != nil {
			return err
		}
	}
	return nil
}
