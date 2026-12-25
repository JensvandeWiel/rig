package api_test

import (
	"fmt"
	"os"
	"testing"

	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	// A socket's path may be 103 bytes. The temporary directory of macOS takes
	// most of that.
	if err := os.Setenv("TMPDIR", "/tmp"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	goleak.VerifyTestMain(m)
}
