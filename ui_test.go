package main

import (
	"testing"
	"time"
)

func TestHuman(t *testing.T) {
	for in, want := range map[int64]string{512: "512 B", 34_000: "34 KB", 412_300_000: "412 MB", 1_430_000_000: "1.4 GB", 1_300_000_000_000: "1.3 TB"} {
		if got := human(in); got != want {
			t.Errorf("human(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestDuration(t *testing.T) {
	for in, want := range map[time.Duration]string{4 * time.Second: "4s", 68 * time.Second: "1m 08s", 62 * time.Minute: "1h 02m"} {
		if got := duration(in); got != want {
			t.Errorf("duration(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestClip(t *testing.T) {
	if got := clip("Nia Liston The Merciless Maiden", 10, "…"); got != "Nia Listo…" {
		t.Errorf("clip = %q", got)
	}
	if got := clip("short", 10, "~"); got != "short" {
		t.Errorf("clip = %q", got)
	}
}
