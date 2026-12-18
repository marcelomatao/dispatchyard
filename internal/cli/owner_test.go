package cli

import (
	"os"
	"testing"
)

// Local mode's server names as its owner the user it runs as, whose calls
// through the socket are the install's operator.
func TestLocalOwnerIsThisUser(t *testing.T) {
	owner, ok := localOwner()
	if !ok {
		t.Fatal("localOwner() found no user id")
	}
	if int(owner.UID) != os.Geteuid() {
		t.Errorf("owner uid = %d, want %d", owner.UID, os.Geteuid())
	}
}
