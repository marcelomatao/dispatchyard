package cli

import "github.com/marcelomatao/dispatchyard/internal/plugins"

// checkPlugins reads the plugins file, if there is one, and checks that
// every plugin it approves is signed by a trusted publisher and has what
// it needs, so that the broker refuses at start a plugin it could not
// start later. The plugins themselves start with the work that uses them.
func checkPlugins(file, dir string) error {
	if file == "" {
		return nil
	}
	a, err := plugins.LoadApprovals(file)
	if err != nil {
		return err
	}
	h := plugins.Host{Approvals: a, Dir: dir}
	return h.Check()
}
