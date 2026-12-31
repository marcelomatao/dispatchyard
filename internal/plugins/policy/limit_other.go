//go:build !linux

package policy

// limit ends this process once it uses more memory than it may. Outside
// Linux the system does not take a limit under what a process has mapped.
// The plugin ends the process when its time is up, so it limits that too.
func limit() error {
	go watchMemory()
	return nil
}
