package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"time"
)

// remuxToMKV copies every stream from inputFile into a Matroska container at
// outputFile without re-encoding (ffmpeg -map 0 -c copy). Stream dispositions
// such as the forced flag are preserved. ffmpeg's output goes to out, and to
// the terminal as well when raw is set.
func remuxToMKV(ctx context.Context, inputFile, outputFile string, out io.Writer, raw bool) error {
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-nostdin",
		"-loglevel", "error",
		"-i", inputFile,
		"-map", "0",
		"-c", "copy",
		"-y",
		outputFile,
	)
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdout = out
	cmd.Stderr = out
	if raw {
		cmd.Stderr = io.MultiWriter(out, os.Stderr)
	}
	if err := cmd.Run(); err != nil {
		// Don't leave a partial file behind for Sonarr to import.
		os.Remove(outputFile)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	return nil
}
