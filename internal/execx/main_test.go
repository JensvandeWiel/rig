package execx_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"go.uber.org/goleak"

	"github.com/JensvandeWiel/rig/internal/execx"
)

// _helper makes the test binary print its ID and then Exec its arguments, with
// the variable's value as their PATH.
const _helper = "RIG_TEST_EXEC"

func TestMain(m *testing.M) {
	if path := os.Getenv(_helper); path != "" {
		fmt.Fprintln(os.Stdout, os.Getpid())
		err := execx.Runner{}.Exec(context.Background(), os.Args[1:], []string{"PATH=" + path, "GREETING=hello"})
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	goleak.VerifyTestMain(m)
}
