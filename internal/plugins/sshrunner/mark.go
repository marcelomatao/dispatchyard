package sshrunner

import (
	"fmt"

	"golang.org/x/crypto/ssh"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
)

// userMarks is where marks are kept on a machine: in the login user's
// runtime folder, which every runner that logs in as that user sees, and
// which is there as long as the user's manager is.
const userMarks = `/run/user/$(id -u)/dispatchyard-used`

// keepMark keeps mark, a signature's, in the folder marks on c's machine, and
// refuses it when it is there. Making a folder either makes it or finds it,
// so of two runners that ask at once, one is refused. Marks too old to matter
// are removed.
func keepMark(c *ssh.Client, marks, mark string) error {
	keep := int(2*stepsign.MarkFor.Minutes()) + 1
	said, err := output(c, fmt.Sprintf(`d=%s; mkdir -m 700 "$d" 2>/dev/null; `+
		`find "$d" -mindepth 1 -maxdepth 1 -type d -mmin +%d -exec rmdir {} + 2>/dev/null; `+
		`if mkdir "$d/%s" 2>/dev/null; then echo new; elif [ -d "$d/%s" ]; then echo used; fi`, marks, keep, mark, mark))
	switch {
	case said == "new" && err == nil:
		return nil
	case said == "used":
		return runner.ErrUsed
	}
	return status.Errorf(codes.FailedPrecondition, "sshrunner: the step's signature could not be marked as used on its machine, in %s: %q, %v", marks, said, err)
}
