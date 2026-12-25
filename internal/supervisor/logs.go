package supervisor

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/JensvandeWiel/rig/internal/core"
)

const (
	_dirPerm  = 0o700
	_filePerm = 0o600
	// _maxLine splits lines that are longer.
	_maxLine = 64 * 1024
	// _chunk is how much of a log is read at a time.
	_chunk = 64 * 1024
	// _maxFile is the size at which a log file is rotated. One older file is
	// kept.
	_maxFile = 10 * 1024 * 1024
	_suffix  = ".jsonl"
	_old     = ".1"
)

// LogsOptions configures [Logs].
type LogsOptions struct {
	// Dir holds a directory of log files for each instance.
	Dir string
	// MaxFile is the size at which a file is rotated; 0 is 10 MiB.
	MaxFile int64
}

// Logs keeps JSON lines for each instance and process.
type Logs struct {
	opts LogsOptions

	mu sync.Mutex
	// next is the sequence number of each instance's next line.
	next map[string]uint64
}

// NewLogs returns the logs under opts.Dir.
func NewLogs(opts LogsOptions) *Logs {
	if opts.MaxFile == 0 {
		opts.MaxFile = _maxFile
	}
	return &Logs{opts: opts, next: map[string]uint64{}}
}

// Append adds one line.
func (l *Logs) Append(key core.ProcessKey, stream, text string) error {
	path, err := l.path(key)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	next, known := l.next[key.Instance]
	if !known {
		// Continue where an earlier daemon stopped.
		entries, readErr := l.newest(key.Instance)
		if readErr != nil {
			return readErr
		}
		next = 1
		if len(entries) > 0 {
			next = entries[len(entries)-1].Seq + 1
		}
	}
	line, err := json.Marshal(core.LogEntry{
		Seq: next, Time: time.Now().UTC(), Process: key.Name, Stream: stream, Text: text,
	})
	if err != nil {
		return fmt.Errorf("encode a log line: %w", err)
	}
	if err = l.write(path, append(line, '\n')); err != nil {
		return err
	}
	l.next[key.Instance] = next + 1
	return nil
}

// Read returns the lines of an instance with a sequence number above after, in
// order: with a limit only the newest ones. Without processes it reads all of
// them.
func (l *Logs) Read(instance string, processes []string, after uint64, limit int) ([]core.LogEntry, error) {
	files, err := l.open(instance, processes, after)
	if err != nil {
		return nil, err
	}
	// Read without the lock: a line that is written meanwhile does not wait, and
	// one that is rotated away stays open.
	return collect(files, after, limit)
}

// open returns the log files as they are at one moment.
func (l *Logs) open(instance string, processes []string, after uint64) ([]snapshot, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// The one that writes knows without looking when there is nothing new.
	if next, known := l.next[instance]; known && after+1 >= next {
		return nil, nil
	}
	return l.snapshots(instance, processes)
}

// newest returns the last line of an instance, if it has any.
func (l *Logs) newest(instance string) ([]core.LogEntry, error) {
	files, err := l.snapshots(instance, nil)
	if err != nil {
		return nil, err
	}
	return collect(files, 0, 1)
}

func (l *Logs) path(key core.ProcessKey) (string, error) {
	// Both parts become file names.
	for _, part := range []string{key.Instance, key.Name} {
		if err := checkName(part); err != nil {
			return "", err
		}
	}
	return filepath.Join(l.opts.Dir, key.Instance, key.Name+_suffix), nil
}

// checkName reports whether part is one name of a path, and means itself in a
// pattern.
func checkName(part string) error {
	if part == "" || part != filepath.Base(part) || strings.HasPrefix(part, ".") || strings.ContainsAny(part, `/*?[\`) {
		return fmt.Errorf("%q cannot name a log", part)
	}
	return nil
}

func (l *Logs) write(path string, line []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), _dirPerm); err != nil {
		return fmt.Errorf("create the log directory: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("look at the log: %w", err)
	}
	if err == nil && info.Size()+int64(len(line)) > l.opts.MaxFile {
		if err = os.Rename(path, path+_old); err != nil {
			return fmt.Errorf("rotate the log: %w", err)
		}
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, _filePerm)
	if err != nil {
		return fmt.Errorf("open the log: %w", err)
	}
	cut, cutErr := cutOff(file)
	if cut {
		// A crash cut the last line short. It may not take this one with it.
		line = append([]byte{'\n'}, line...)
	}
	_, writeErr := file.Write(line)
	if err = errors.Join(cutErr, writeErr, file.Close()); err != nil {
		return fmt.Errorf("write the log: %w", err)
	}
	return nil
}

// cutOff reports whether the file ends in the middle of a line.
func cutOff(file *os.File) (bool, error) {
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return false, err
	}
	last := make([]byte, 1)
	if _, err = file.ReadAt(last, info.Size()-1); err != nil {
		return false, err
	}
	return last[0] != '\n', nil
}

// snapshot is a log file and the size it had.
type snapshot struct {
	file *os.File
	size int64
}

func (l *Logs) snapshots(instance string, processes []string) ([]snapshot, error) {
	if err := checkName(instance); err != nil {
		return nil, err
	}
	found, err := filepath.Glob(filepath.Join(l.opts.Dir, instance, "*"+_suffix+"*"))
	if err != nil {
		return nil, fmt.Errorf("list the logs: %w", err)
	}
	var out []snapshot
	for _, path := range found {
		name, _, _ := strings.Cut(filepath.Base(path), _suffix)
		if len(processes) > 0 && !slices.Contains(processes, name) {
			continue
		}
		file, openErr := os.Open(path)
		if openErr != nil {
			return nil, errors.Join(fmt.Errorf("read the log: %w", openErr), closeAll(out))
		}
		info, statErr := file.Stat()
		if statErr != nil {
			return nil, errors.Join(fmt.Errorf("read the log: %w", statErr), file.Close(), closeAll(out))
		}
		out = append(out, snapshot{file: file, size: info.Size()})
	}
	return out, nil
}

func closeAll(files []snapshot) error {
	failures := make([]error, 0, len(files))
	for _, f := range files {
		failures = append(failures, f.file.Close())
	}
	return errors.Join(failures...)
}

// collect merges the newest lines of the files, and closes them.
func collect(files []snapshot, after uint64, limit int) ([]core.LogEntry, error) {
	out := []core.LogEntry{}
	failures := make([]error, 0, len(files)+1)
	for _, f := range files {
		entries, err := backwards(f, after, limit)
		failures = append(failures, err)
		out = append(out, entries...)
	}
	if err := errors.Join(append(failures, closeAll(files))...); err != nil {
		return nil, fmt.Errorf("read the logs: %w", err)
	}
	slices.SortFunc(out, func(a, b core.LogEntry) int { return cmp.Compare(a.Seq, b.Seq) })
	if limit > 0 {
		out = out[max(0, len(out)-limit):]
	}
	return out, nil
}

// backwards reads a file from its end, as far as the lines are wanted. Their
// numbers only rise, so an old one ends the search.
func backwards(f snapshot, after uint64, limit int) ([]core.LogEntry, error) {
	out := []core.LogEntry{}
	// rest is the end of a line that starts in an earlier part of the file.
	var rest []byte
	for end := f.size; end > 0; {
		start := max(end-_chunk, 0)
		part := make([]byte, end-start, end-start+int64(len(rest)))
		if _, err := f.file.ReadAt(part, start); err != nil {
			return out, err
		}
		lines := bytes.Split(append(part, rest...), []byte{'\n'})
		end, rest = start, nil
		if start > 0 {
			rest, lines = lines[0], lines[1:]
		}
		for _, line := range slices.Backward(lines) {
			var entry core.LogEntry
			// A line cut off by a crash is skipped.
			if json.Unmarshal(line, &entry) != nil {
				continue
			}
			if entry.Seq <= after {
				return out, nil
			}
			out = append(out, entry)
			if len(out) == limit {
				return out, nil
			}
		}
	}
	return out, nil
}
