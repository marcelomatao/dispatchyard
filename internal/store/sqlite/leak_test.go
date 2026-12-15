package sqlite_test

import (
	"testing"

	"go.uber.org/goleak"
)

// beforeTests, when set, runs before any test; the kill-during-write test
// uses it to run the writer child process from the same test binary.
var beforeTests func()

// TestMain fails the package's tests if any goroutine they started is still
// running when they end.
func TestMain(m *testing.M) {
	if beforeTests != nil {
		beforeTests()
	}
	goleak.VerifyTestMain(m)
}
