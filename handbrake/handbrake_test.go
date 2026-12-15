package handbrake

import (
	"testing"
	"time"
)

func TestParseProgress(t *testing.T) {
	p, ok := ParseProgress("Encoding: task 1 of 1, 52.30 % (481.00 fps, avg 490.00 fps, ETA 00h01m29s)")
	if !ok || p.Percent != 52.3 || p.FPS != 481 || p.ETA != 89*time.Second {
		t.Fatalf("got %+v %v", p, ok)
	}
	p, ok = ParseProgress("Encoding: task 1 of 1, 0.42 %")
	if !ok || p.Percent != 0.42 || p.FPS != 0 {
		t.Fatalf("early line: got %+v %v", p, ok)
	}
	if _, ok := ParseProgress("[16:53:53] hb_init: starting libhb thread"); ok {
		t.Fatal("log line parsed as progress")
	}
}
