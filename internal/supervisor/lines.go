package supervisor

import (
	"bytes"
	"strings"
)

// lines turns written bytes into lines. It is used by one goroutine at a time.
type lines struct {
	emit func(string)
	rest []byte
}

// Write implements [io.Writer]. It never fails: a process must not stop
// because its log cannot be written.
func (l *lines) Write(p []byte) (int, error) {
	l.rest = append(l.rest, p...)
	for {
		end := bytes.IndexByte(l.rest, '\n')
		switch {
		case end >= 0 && end <= _maxLine:
			l.emit(strings.TrimSuffix(string(l.rest[:end]), "\r"))
			l.rest = l.rest[end+1:]
		case len(l.rest) > _maxLine:
			l.emit(string(l.rest[:_maxLine]))
			l.rest = l.rest[_maxLine:]
		default:
			return len(p), nil
		}
	}
}

// flush emits a last line that had no newline.
func (l *lines) flush() {
	if len(l.rest) > 0 {
		l.emit(string(l.rest))
		l.rest = nil
	}
}
