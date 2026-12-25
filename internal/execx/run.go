package execx

import (
	"context"
	"fmt"
	"io"
	"os/exec"
)

// Run runs a command in dir with env as its whole environment, and passes what
// it prints on. The command is looked up in the PATH of that environment.
func (Runner) Run(ctx context.Context, dir string, args, env []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("no command to run in %s", dir)
	}
	path, err := lookPath(args[0], env)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, args[1:]...)
	cmd.Args[0] = args[0]
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err = cmd.Run(); err != nil {
		return fmt.Errorf("run %s: %w", args[0], err)
	}
	return nil
}
