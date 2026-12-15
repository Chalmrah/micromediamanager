package main

import (
	"bytes"
	"io"
	"strings"
	"sync"
)

// tailBuffer keeps the last few lines a tool printed, so a failure can show
// why without the output being kept anywhere. HandBrake's \r progress
// redraws are dropped.
type tailBuffer struct {
	mu      sync.Mutex
	streams []*tailStream
	lines   []string
	max     int
}

// tailStream splits one stream into lines. stdout and stderr each need their
// own: HandBrake's progress line has no line ending, so a shared buffer would
// glue the next stderr line onto it.
type tailStream struct {
	t       *tailBuffer
	partial []byte
}

func newTailBuffer(max int) *tailBuffer { return &tailBuffer{max: max} }

// Stream returns a writer for one of the tool's output streams.
func (t *tailBuffer) Stream() io.Writer {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := &tailStream{t: t}
	t.streams = append(t.streams, s)
	return s
}

func (s *tailStream) Write(p []byte) (int, error) {
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	s.partial = append(s.partial, p...)
	for {
		i := bytes.IndexAny(s.partial, "\r\n")
		if i < 0 {
			break
		}
		s.t.add(string(s.partial[:i]))
		s.partial = s.partial[i+1:]
	}
	return len(p), nil
}

func (t *tailBuffer) add(line string) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "Encoding: task") {
		return
	}
	t.lines = append(t.lines, line)
	if len(t.lines) > t.max {
		t.lines = t.lines[len(t.lines)-t.max:]
	}
}

// reason is the most useful single line: the last one that mentions an
// error or failure, else the last line.
func (t *tailBuffer) reason() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range t.streams {
		if len(s.partial) > 0 {
			t.add(string(s.partial))
			s.partial = nil
		}
	}
	for i := len(t.lines) - 1; i >= 0; i-- {
		l := strings.ToLower(t.lines[i])
		if strings.Contains(l, "error") || strings.Contains(l, "fail") || strings.Contains(l, "invalid") {
			return t.lines[i]
		}
	}
	if len(t.lines) > 0 {
		return t.lines[len(t.lines)-1]
	}
	return ""
}
