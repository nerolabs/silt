// Package logfile is the file-sink Logger adapter: one grep-able line
// per event, written to a debug.log (or any io.Writer). This is what
// turns a one-off failure in the field into an artifact that can be
// pulled into a bug report and diagnosed — the whole point of the
// -debug flag.
//
// Line shape:
//
//	2026-07-26T17:03:09.412Z warn dial failed to=ab12… addr=1.2.3.4:4001 err="connection refused"
//
// Values render with %v; anything containing a space or '"' is quoted
// so a line always splits cleanly on spaces outside quotes.
package logfile

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nerolabs/silt/ports"
)

type Sink struct {
	min ports.LogLevel
	now func() time.Time

	mu sync.Mutex
	w  io.Writer
	c  io.Closer

	// Set by Open only: the file rotates when a line would take it past max.
	path string
	size int64
	max  int64
}

var _ ports.Logger = (*Sink)(nil)

// New logs everything at or above (i.e. numerically <=) min to w.
func New(w io.Writer, min ports.LogLevel) *Sink {
	return &Sink{w: w, min: min, now: time.Now}
}

// MaxFileBytes and KeptFiles bound the disk a log can take: the live file plus KeptFiles older ones
// (debug.log.1 is the newest), each at most MaxFileBytes. Older lines are deleted.
const (
	MaxFileBytes = 64 << 20
	KeptFiles    = 3
)

// Open appends to the file at path, creating it if needed. Only the owner can read it: its lines
// name the addresses of other people's nodes.
func Open(path string, min ports.LogLevel) (*Sink, error) {
	s := &Sink{min: min, now: time.Now, path: path, max: MaxFileBytes}
	if err := s.open(); err != nil {
		return nil, err
	}
	for i := 1; i <= KeptFiles; i++ {
		_ = os.Chmod(s.old(i), 0o600) // absent is fine
	}
	return s, nil
}

func (s *Sink) old(i int) string { return fmt.Sprintf("%s.%d", s.path, i) }

func (s *Sink) open() error {
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("logfile: %w", err)
	}
	if err := f.Chmod(0o600); err != nil && runtime.GOOS != "windows" { // a file from an older build
		f.Close()
		return fmt.Errorf("logfile: %w", err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return fmt.Errorf("logfile: %w", err)
	}
	s.w, s.c, s.size = f, f, st.Size()
	return nil
}

// rotate moves each file up one number, dropping the oldest, and starts a new one. Called with mu
// held. If the move fails the log goes on in the same file: a log line never stops a node.
func (s *Sink) rotate() {
	s.c.Close()
	for i := KeptFiles - 1; i >= 1; i-- {
		_ = os.Rename(s.old(i), s.old(i+1))
	}
	_ = os.Rename(s.path, s.old(1))
	if err := s.open(); err != nil {
		s.w, s.c = io.Discard, nil
		fmt.Fprintf(os.Stderr, "log: stopped, could not reopen %s: %v\n", s.path, err)
		return
	}
	if s.size >= s.max { // the move failed: try again only after another full file's worth
		s.size = 0
	}
}

func (s *Sink) Enabled(l ports.LogLevel) bool { return l <= s.min }

func (s *Sink) Log(lvl ports.LogLevel, event string, kv ...any) {
	if !s.Enabled(lvl) {
		return
	}
	var b strings.Builder
	b.WriteString(s.now().UTC().Format("2006-01-02T15:04:05.000Z"))
	b.WriteByte(' ')
	b.WriteString(lvl.String())
	b.WriteByte(' ')
	b.WriteString(event)
	for i := 0; i+1 < len(kv); i += 2 {
		b.WriteByte(' ')
		fmt.Fprintf(&b, "%v", kv[i])
		b.WriteByte('=')
		v := fmt.Sprintf("%v", kv[i+1])
		if strings.ContainsAny(v, " \"") {
			v = fmt.Sprintf("%q", v)
		}
		b.WriteString(v)
	}
	b.WriteByte('\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.max > 0 && s.c != nil && s.size > 0 && s.size+int64(b.Len()) > s.max {
		s.rotate()
	}
	n, _ := s.w.Write([]byte(b.String()))
	s.size += int64(n)
}

// Close flushes nothing (writes are unbuffered) but releases the file.
func (s *Sink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c != nil {
		return s.c.Close()
	}
	return nil
}
