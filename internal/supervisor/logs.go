package supervisor

import (
	"bufio"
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
	// _jsonGrowth is more than a line can grow when encoded as JSON.
	_jsonGrowth = 8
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
		entries, readErr := l.read(key.Instance, nil, 0)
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
// order. Without processes it reads all of them.
func (l *Logs) Read(instance string, processes []string, after uint64) ([]core.LogEntry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// The one that writes knows without looking when there is nothing new.
	if next, known := l.next[instance]; known && after+1 >= next {
		return nil, nil
	}
	return l.read(instance, processes, after)
}

func (l *Logs) path(key core.ProcessKey) (string, error) {
	// Both parts become file names.
	for _, part := range []string{key.Instance, key.Name} {
		if part == "" || part != filepath.Base(part) || strings.HasPrefix(part, ".") {
			return "", fmt.Errorf("%q cannot name a log", part)
		}
	}
	return filepath.Join(l.opts.Dir, key.Instance, key.Name+_suffix), nil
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

func (l *Logs) read(instance string, processes []string, after uint64) ([]core.LogEntry, error) {
	found, err := filepath.Glob(filepath.Join(l.opts.Dir, instance, "*"+_suffix+"*"))
	if err != nil {
		return nil, fmt.Errorf("list the logs: %w", err)
	}
	var out []core.LogEntry
	for _, path := range found {
		name, _, _ := strings.Cut(filepath.Base(path), _suffix)
		if len(processes) > 0 && !slices.Contains(processes, name) {
			continue
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, fmt.Errorf("read the log: %w", readErr)
		}
		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(nil, _jsonGrowth*_maxLine)
		for scanner.Scan() {
			var entry core.LogEntry
			// A line cut off by a crash is skipped.
			if json.Unmarshal(scanner.Bytes(), &entry) == nil && entry.Seq > after {
				out = append(out, entry)
			}
		}
		if err = scanner.Err(); err != nil {
			return nil, fmt.Errorf("read the log %s: %w", path, err)
		}
	}
	slices.SortFunc(out, func(a, b core.LogEntry) int { return cmp.Compare(a.Seq, b.Seq) })
	return out, nil
}
