package handbrake

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"time"
)

// Progress is one parsed HandBrakeCLI status line.
type Progress struct {
	Percent float64
	FPS     float64 // 0 until HandBrake reports a rate
	ETA     time.Duration
}

// Run encodes inputFile to HEVC MKV at outputFile. HandBrake's stdout and
// stderr are copied to the given writers; stdout progress lines are parsed
// and passed to onProgress. With raw set, both streams also go to the
// terminal untouched. On failure the partial output is removed and the *exec.ExitError (or the
// context error) is returned.
func Run(ctx context.Context, inputFile, outputFile string, quality int, stdout, stderr io.Writer, raw bool, onProgress func(Progress)) error {
	cmdArgs := []string{
		"--encoder", "nvenc_h265",
		// NVENC presets are fastest..slowest (not x265 names like "veryslow",
		// which HandBrake silently ignores). Medium is the speed/quality
		// balance this tool has always effectively encoded at.
		"--encoder-preset=medium",
		"--encoder-profile=main",
		"--all-audio",
		// Pass every audio track through untouched. Without an encoder,
		// --all-audio falls back to HandBrakeCLI's default: a 128 kb/s stereo
		// MP3 re-encode that downmixes 5.1. Codecs HandBrake can't pass
		// through (PCM, Vorbis) become AAC instead.
		"--aencoder", "copy",
		"--audio-copy-mask", "aac,ac3,eac3,truehd,dts,dtshd,mp2,mp3,flac,opus",
		"--audio-fallback", "av_aac",
		"--all-subtitles",
		"-q", strconv.Itoa(quality),
		"-f", "av_mkv",
		"--input", inputFile,
		"--output", outputFile,
	}

	cmd := exec.CommandContext(ctx, "handbrakecli", cmdArgs...)
	cmd.WaitDelay = 5 * time.Second

	cmd.Stderr = stderr
	if raw {
		stdout = io.MultiWriter(stdout, os.Stdout)
		cmd.Stderr = io.MultiWriter(stderr, os.Stderr)
	}

	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	sc := bufio.NewScanner(io.TeeReader(pipe, stdout))
	sc.Split(scanCRLF)
	for sc.Scan() {
		if p, ok := ParseProgress(sc.Text()); ok && onProgress != nil {
			onProgress(p)
		}
	}

	err = cmd.Wait()
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		// Don't leave a partial file behind for Sonarr to import.
		os.Remove(outputFile)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	return nil
}

// HandBrakeCLI redraws its status with \r, so split on either line ending.
func scanCRLF(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// "Encoding: task 1 of 1, 52.30 % (481.00 fps, avg 490.00 fps, ETA 00h00m29s)"
// The parenthesised part is missing for the first second or so.
var progressRe = regexp.MustCompile(`Encoding: task \d+ of \d+, ([\d.]+) %(?: \(([\d.]+) fps, avg [\d.]+ fps, ETA (\d+)h(\d+)m(\d+)s\))?`)

// ParseProgress extracts percent, current fps and ETA from a status line.
func ParseProgress(line string) (Progress, bool) {
	m := progressRe.FindStringSubmatch(line)
	if m == nil {
		return Progress{}, false
	}
	var p Progress
	p.Percent, _ = strconv.ParseFloat(m[1], 64)
	if m[2] != "" {
		p.FPS, _ = strconv.ParseFloat(m[2], 64)
		h, _ := strconv.Atoi(m[3])
		mi, _ := strconv.Atoi(m[4])
		s, _ := strconv.Atoi(m[5])
		p.ETA = time.Duration(h)*time.Hour + time.Duration(mi)*time.Minute + time.Duration(s)*time.Second
	}
	return p, true
}
