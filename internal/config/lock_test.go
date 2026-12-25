package config_test

import (
	"testing"

	"github.com/JensvandeWiel/rig/internal/config"
)

func TestALockHasNothingAfterIt(t *testing.T) {
	t.Parallel()
	const lock = `{"version":1,"minRigVersion":"0.1.0","settingsHash":"x","providers":{}}`
	if _, err := (config.Codec{}).DecodeLock([]byte(lock + "\n")); err != nil {
		t.Fatal(err)
	}
	for _, more := range []string{" trailing", " {}", "}"} {
		if _, err := (config.Codec{}).DecodeLock([]byte(lock + more)); err == nil {
			t.Errorf("%q after the lock was accepted", more)
		}
	}
}
