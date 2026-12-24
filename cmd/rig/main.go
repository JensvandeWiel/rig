// Command rig gives a Laravel project, and every git worktree of it, its own
// reproducible local environment. It is still in the design stage.
package main

import (
	"log/slog"
	"os"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	logger.Info("rig is in the design stage and has no commands yet")
}
