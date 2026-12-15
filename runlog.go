package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// runLog is the full record of a run: every file and decision, plus the raw
// output of HandBrake, ffmpeg and mkvpropedit. The terminal only shows rows.
type runLog struct {
	io.Writer
	path string
}

func openRunLog() (*runLog, error) {
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return &runLog{Writer: io.Discard}, err
		}
		state = filepath.Join(home, ".local", "state")
	}
	dir := filepath.Join(state, "micromediamanager")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return &runLog{Writer: io.Discard}, err
	}
	path := filepath.Join(dir, "last-run.txt")
	f, err := os.Create(path)
	if err != nil {
		return &runLog{Writer: io.Discard}, err
	}
	return &runLog{Writer: f, path: path}, nil
}

func (l *runLog) Printf(format string, args ...any) {
	fmt.Fprintf(l, "%s  %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}
