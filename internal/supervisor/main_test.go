package supervisor_test

import (
	"os"
	"testing"
	"time"

	"go.uber.org/goleak"
)

// _sleeper makes the test binary only sleep.
const _sleeper = "RIG_TEST_SLEEPER"

func TestMain(m *testing.M) {
	if os.Getenv(_sleeper) != "" {
		time.Sleep(time.Minute)
		return
	}
	goleak.VerifyTestMain(m)
}
