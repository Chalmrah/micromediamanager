package main

import "testing"

func TestTailBufferReason(t *testing.T) {
	// stdout's progress line has no ending; stderr's error must stay separate.
	tb := newTailBuffer(5)
	out, errw := tb.Stream(), tb.Stream()
	errw.Write([]byte("[17:00] hb_init: starting\n"))
	out.Write([]byte("\rEncoding: task 1 of 1, 32.00 %"))
	errw.Write([]byte("[17:00:02] nvenc: CreateEncoder failed\nHandBrake has exited.\n"))
	if got := tb.reason(); got != "[17:00:02] nvenc: CreateEncoder failed" {
		t.Fatalf("reason = %q", got)
	}
	tb = newTailBuffer(5)
	tb.Stream().Write([]byte("only line, no newline"))
	if got := tb.reason(); got != "only line, no newline" {
		t.Fatalf("reason = %q", got)
	}
}
