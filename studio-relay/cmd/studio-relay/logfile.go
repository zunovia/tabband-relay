package main

import (
	"os"
	"path/filepath"
	"sync"
)

// LogFileName is the relay's log inside the settings folder. The windowed
// (no console) Windows build has no standard output, so it writes here.
const LogFileName = "relay.log"

// maxLogBytes is how big the log may get before it is moved to relay.log.1
// (replacing the older one). The log is therefore at most about twice this.
const maxLogBytes = 1 << 20

// logFile is an io.Writer that appends to a file and keeps it small.
type logFile struct {
	path string
	max  int64

	mu   sync.Mutex
	f    *os.File
	size int64
}

func openLogFile(dir string, max int64) (*logFile, error) {
	l := &logFile{path: filepath.Join(dir, LogFileName), max: max}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *logFile) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, st.Size()
	return nil
}

func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return len(p), nil // logging must never stop the relay
	}
	if l.size+int64(len(p)) > l.max && l.size > 0 {
		_ = l.f.Close()
		_ = os.Remove(l.path + ".1")
		_ = os.Rename(l.path, l.path+".1")
		if err := l.open(); err != nil {
			l.f = nil
			return len(p), nil
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	if err != nil {
		return len(p), nil
	}
	return n, nil
}

func (l *logFile) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
