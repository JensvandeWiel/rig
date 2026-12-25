package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
	"time"

	"github.com/JensvandeWiel/rig/internal/core"
)

// position is how far a followed file has been read.
type position struct {
	file   fs.FileInfo
	offset int64
}

// endOf is the end of the file as it is now; the start when there is none.
func endOf(path string) position {
	info, err := os.Stat(path)
	if err != nil {
		return position{}
	}
	return position{file: info, offset: info.Size()}
}

// tail follows a file the application writes until ctx ends. It starts over
// when the file is replaced or cut short.
func (s *Supervisor) tail(ctx context.Context, key core.ProcessKey, path string, from position) {
	out := &lines{emit: s.emit(ctx, key, "file")}
	ticker := time.NewTicker(s.opts.TailInterval)
	defer ticker.Stop()
	failed := false
	for {
		last := false
		select {
		case <-ctx.Done():
			// What was written since the last tick is still wanted.
			last = true
		case <-ticker.C:
		}
		err := readFrom(path, &from, out)
		// Report a lasting failure once, not at every tick.
		if err != nil && !failed {
			s.opts.Logger.WarnContext(ctx, "cannot follow a log", "path", path, "error", err)
		}
		failed = err != nil
		if last {
			out.flush()
			return
		}
	}
}

func readFrom(path string, at *position, out io.Writer) error {
	// Without blocking: the project may put a pipe or a device there.
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a file")
	}
	if (at.file != nil && !os.SameFile(at.file, info)) || info.Size() < at.offset {
		at.offset = 0
	}
	at.file = info
	if _, err = file.Seek(at.offset, io.SeekStart); err != nil {
		return fmt.Errorf("seek: %w", err)
	}
	// No further than it was when looked at, so that a tick ends.
	n, err := io.Copy(out, io.LimitReader(file, info.Size()-at.offset))
	at.offset += n
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	return nil
}
