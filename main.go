// micromediamanager imports episodes from a source folder into a Sonarr
// library: it matches each file to a Sonarr episode, transcodes H.264 to HEVC
// with HandBrake (HEVC is remuxed or copied), clears bogus forced subtitle
// flags, then triggers a rescan of every series it touched.
//
// Usage:
//
//	micromediamanager -c <config.json> -s <source folder> [-d]
//
// Output is one row per file to import, a progress row for the file in
// flight, then a summary. Glyphs fall back to ASCII when the locale isn't
// UTF-8 or TERM=linux; colour is off when stdout/stderr aren't terminals or
// NO_COLOR is set.
//
// Environment:
//
//	MMM_RAW=1       show HandBrake and ffmpeg output as-is, with no progress row
//	NO_COLOR        disable colour
//	XDG_STATE_HOME  where the run log goes (default ~/.local/state)
//
// Every decision and all tool output is written to
// $XDG_STATE_HOME/micromediamanager/last-run.txt, replaced on each run.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"micromediamanager/handbrake"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/pflag"
	"golift.io/starr/sonarr"
)

var (
	configFile   string
	sourceFolder string
	version      bool
	dryRun       bool
	goVersion    = runtime.Version()
	buildDate    = "unknown"
	buildCommit  = "dev"
	buildVersion = "unknown"
)

// job is one file that matched a Sonarr episode with no file yet.
type job struct {
	file    string // source file name
	srcPath string
	dstPath string
	name    string // "Series Title S01E02"
	action  string // transcode, remux, copy
	codec   string
	srcSize int64
	series  *sonarr.Series
}

// unmatchedSet collects unmatched files under one title each, so the summary
// can say "Title  05, 06" instead of listing every file.
type unmatchedSet struct {
	order    []string
	episodes map[string][]string
	count    int
}

func (u *unmatchedSet) add(title, episode string) {
	if u.episodes == nil {
		u.episodes = map[string][]string{}
	}
	if _, ok := u.episodes[title]; !ok {
		u.order = append(u.order, title)
		u.episodes[title] = nil
	}
	if episode != "" {
		u.episodes[title] = append(u.episodes[title], episode)
	}
	u.count++
}

func (u *unmatchedSet) lines() []string {
	var out []string
	for _, t := range u.order {
		if eps := u.episodes[t]; len(eps) > 0 {
			out = append(out, t+"  "+strings.Join(eps, ", "))
		} else {
			out = append(out, t)
		}
	}
	return out
}

func main() {
	pflag.StringVarP(&configFile, "configFile", "c", "", "Location of config json")
	pflag.StringVarP(&sourceFolder, "sourceFolder", "s", "", "Location of source media folder")
	pflag.BoolVarP(&version, "version", "v", false, "Displays version information")
	pflag.BoolVarP(&dryRun, "dry-run", "d", false, "Preview actions without transcoding, copying, or triggering rescans")
	pflag.Parse()

	if version {
		fmt.Printf("MicroMediaManager  %s\n- commit hash: %s\n- build date: %s\n- go version: %s\n", buildVersion, buildCommit, buildDate, goVersion)
		os.Exit(0)
	}

	ui := newUI()
	raw := os.Getenv("MMM_RAW") == "1"

	if configFile == "" || sourceFolder == "" {
		ui.fatal("Both --configFile and --sourceFolder are needed.",
			"micromediamanager -c <config.json> -s <source folder> [-d]")
	}

	checkDependencies(ui)

	if abs, err := filepath.Abs(sourceFolder); err == nil {
		sourceFolder = abs
	}

	rl, err := openRunLog()
	if err != nil {
		ui.summaryLine(rowWarn, []string{"Can't write the run log, continuing without it: " + err.Error()})
	}
	rl.Printf("micromediamanager %s (%s)  config=%s  source=%s  dry-run=%v", buildVersion, buildCommit, configFile, sourceFolder, dryRun)
	logHint := ""
	if rl.path != "" {
		logHint = "log " + tildify(rl.path)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ui.heading("micromediamanager")

	config, err := ReadConfig(configFile)
	if err != nil {
		ui.fatal("Can't read the config.", tildify(configFile), err.Error())
	}

	client := newSonarrClient(config)
	allSeries, err := client.GetAllSeries()
	if err != nil {
		ui.fatal("Can't fetch the series list from Sonarr.", config.SonarrURL, err.Error())
	}

	entries, err := os.ReadDir(sourceFolder)
	if err != nil {
		ui.fatal("Can't read the source folder.", tildify(sourceFolder), err.Error())
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, e.Name())
		}
	}

	flag := ""
	if dryRun {
		flag = "dry run"
	}
	ui.context([]string{
		tildify(sourceFolder),
		fmt.Sprintf("%d series", len(allSeries)),
		plural(len(files), "file", "files"),
	}, flag)

	httpClient := &http.Client{Timeout: 30 * time.Second}
	if config.IgnoreCertificate {
		httpClient.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		}
	}

	// Plan: match every file before doing any work, so the columns can be
	// sized and the counts are real.
	var (
		jobs         []job
		unmatched    unmatchedSet
		skipped      int
		failed       []string
		episodeCache = map[int64][]*Episode{}
		fetchFailed  = map[int64]bool{}
	)
	for i, name := range files {
		if ctx.Err() != nil {
			break
		}
		ui.status(fmt.Sprintf("matching %d/%d %s %s", i+1, len(files), ui.g.sep, name))

		title, seasonNum, episodeNum, explicitSeason, err := ParseFilename(name)
		if err != nil {
			rl.Printf("unparsed  %s  (%v)", name, err)
			unmatched.add(name, "")
			continue
		}

		series := MatchSeries(allSeries, title)
		if series == nil {
			rl.Printf("no series  %s  (parsed title %q)", name, title)
			unmatched.add(title, fmt.Sprintf("%02d", episodeNum))
			continue
		}

		episodes, ok := episodeCache[series.ID]
		if !ok && !fetchFailed[series.ID] {
			episodes, err = getSeriesEpisodes(config, httpClient, series.ID)
			if err != nil {
				rl.Printf("episode fetch failed for %s: %v", series.Title, err)
				fetchFailed[series.ID] = true
				ui.row(rowFail, series.Title, "match", "", "", "Sonarr episode list failed")
				failed = append(failed, series.Title)
			} else {
				episodeCache[series.ID] = episodes
			}
		}
		if fetchFailed[series.ID] {
			continue
		}

		ep := MatchEpisode(episodes, seasonNum, episodeNum, series.SeriesType == "anime", explicitSeason)
		if ep == nil {
			rl.Printf("no episode  %s  (%s episode %d)", name, series.Title, episodeNum)
			unmatched.add(series.Title, fmt.Sprintf("%02d", episodeNum))
			continue
		}
		if ep.HasFile {
			rl.Printf("skip  %s  (%s S%02dE%02d already has a file)", name, series.Title, ep.SeasonNumber, ep.EpisodeNumber)
			skipped++
			continue
		}

		j := job{
			file:    name,
			srcPath: filepath.Join(sourceFolder, name),
			// Everything is normalised to MKV so the container is consistent
			// and the forced-flag fix always has an MKV to edit.
			dstPath: buildDestinationPath(config, series, ep, ".mkv"),
			name:    fmt.Sprintf("%s S%02dE%02d", series.Title, ep.SeasonNumber, ep.EpisodeNumber),
			series:  series,
		}
		if fi, err := os.Stat(j.srcPath); err == nil {
			j.srcSize = fi.Size()
		}
		j.codec, err = getVideoCodec(j.srcPath)
		if err != nil {
			rl.Printf("probe failed  %s: %v", name, err)
			ui.row(rowFail, j.name, "probe", "", "", "ffprobe failed")
			failed = append(failed, j.name)
			continue
		}
		switch {
		case j.codec == "hevc" && strings.EqualFold(filepath.Ext(name), ".mkv"):
			j.action = "copy"
		case j.codec == "hevc":
			j.action = "remux"
		default:
			j.action = "transcode"
		}
		rl.Printf("plan  %s  ->  %s  (%s, %s)", name, j.dstPath, j.action, j.codec)
		jobs = append(jobs, j)
	}
	ui.clearLive()

	var names, sizes []string
	for _, j := range jobs {
		names = append(names, j.name)
		sizes = append(sizes, human(j.srcSize))
	}
	ui.setColumns(names, sizes)

	// Work.
	var (
		processed      int
		srcBytes       int64
		dstBytes       int64
		subFixFailed   []string
		affectedSeries = map[int64]*sonarr.Series{}
		interrupted    = ctx.Err() != nil
	)
	for _, j := range jobs {
		if ctx.Err() != nil {
			interrupted = true
			break
		}

		if dryRun {
			if tracks, err := englishForcedTracksToClear(j.srcPath); err == nil && len(tracks) > 0 {
				rl.Printf("would clear forced flag on subtitle track(s) %v of %s", tracks, j.name)
			}
			ui.row(rowPlanned, j.name, j.action, human(j.srcSize), "", "")
			processed++
			affectedSeries[j.series.ID] = j.series
			continue
		}

		rl.Printf("start  %s  %s", j.action, j.srcPath)
		if err := os.MkdirAll(filepath.Dir(j.dstPath), 0o755); err != nil {
			rl.Printf("mkdir failed: %v", err)
			ui.row(rowFail, j.name, j.action, "", "", "can't create the season folder")
			failed = append(failed, j.name)
			continue
		}

		start := time.Now()
		if err := runJob(ctx, ui, rl, j, config.HandbrakeQuality, raw); err != nil {
			if ctx.Err() != nil {
				rl.Printf("interrupted during %s of %s", j.action, j.name)
				ui.row(rowFail, j.name, j.action, "", "", "stopped")
				interrupted = true
				break
			}
			rl.Printf("%s failed for %s: %v", j.action, j.name, err)
			ui.row(rowFail, j.name, j.action, "", "", failReason(j.action, err))
			failed = append(failed, j.name)
			continue
		}
		took := time.Since(start)

		var dstSize int64
		if fi, err := os.Stat(j.dstPath); err == nil {
			dstSize = fi.Size()
		}

		kind := rowOK
		if err := fixForcedSubs(j.dstPath, rl); err != nil {
			rl.Printf("forced-flag fix failed for %s: %v", j.name, err)
			subFixFailed = append(subFixFailed, j.name)
			kind = rowWarn
		}

		size := human(j.srcSize)
		if j.action != "copy" {
			size = ui.arrowSize(human(j.srcSize), human(dstSize))
		}
		ui.row(kind, j.name, j.action, size, duration(took), "")
		rl.Printf("done  %s  %s  %s", j.name, size, duration(took))

		processed++
		srcBytes += j.srcSize
		dstBytes += dstSize
		affectedSeries[j.series.ID] = j.series
	}

	// Rescan whatever was imported, even after Ctrl-C, so finished files
	// don't wait for Sonarr's periodic scan.
	var rescanFailed []string
	for _, s := range affectedSeries {
		if dryRun {
			rl.Printf("would rescan %s", s.Title)
			continue
		}
		if _, err := client.SendCommand(&sonarr.CommandRequest{Name: "RescanSeries", SeriesID: s.ID}); err != nil {
			rl.Printf("rescan failed for %s: %v", s.Title, err)
			rescanFailed = append(rescanFailed, s.Title)
		} else {
			rl.Printf("rescan sent for %s", s.Title)
		}
	}

	ui.heading("Done in " + duration(time.Since(ui.start)))

	var okParts []string
	switch {
	case dryRun && processed > 0:
		okParts = append(okParts, fmt.Sprintf("%d to import", processed))
	case processed > 0:
		okParts = append(okParts, fmt.Sprintf("%d processed", processed))
		if saved := srcBytes - dstBytes; saved > 0 {
			okParts = append(okParts, human(saved)+" saved")
		}
	}
	if skipped > 0 {
		okParts = append(okParts, fmt.Sprintf("%d already in Sonarr", skipped))
	}
	if len(okParts) == 0 {
		okParts = []string{"nothing to import"}
	}
	if dryRun {
		ui.summaryLine(rowPlanned, append(okParts, "dry run"))
	} else {
		ui.summaryLine(rowOK, okParts)
	}

	if len(failed) > 0 {
		parts := []string{fmt.Sprintf("%d failed", len(failed))}
		if logHint != "" {
			parts = append(parts, logHint)
		}
		ui.summaryLine(rowFail, parts)
	}
	if unmatched.count > 0 {
		lines := unmatched.lines()
		head := fmt.Sprintf("%d unmatched", unmatched.count)
		if len(lines) == 1 {
			ui.summaryLine(rowWarn, []string{head, lines[0]})
		} else {
			ui.summaryLine(rowWarn, []string{head}, lines...)
		}
	}
	if len(subFixFailed) > 0 {
		ui.summaryLine(rowWarn, []string{
			plural(len(subFixFailed), "forced-subtitle fix failed", "forced-subtitle fixes failed"),
			strings.Join(subFixFailed, ", "),
		})
	}
	if len(rescanFailed) > 0 {
		ui.summaryLine(rowWarn, []string{"rescan failed", strings.Join(rescanFailed, ", ")})
	}

	if interrupted {
		var detail []string
		if rl.path != "" {
			detail = append(detail, tildify(rl.path))
		}
		ui.errLine("Interrupted.", detail...)
		os.Exit(130)
	}
	if len(failed) > 0 {
		os.Exit(1)
	}
}

// runJob does the copy, remux or transcode for one job while drawing its
// progress row.
func runJob(ctx context.Context, ui *UI, rl *runLog, j job, quality int, raw bool) error {
	show := !raw
	if show {
		ui.progress(j.name, 0, "starting", true)
	}

	if j.action == "transcode" {
		return handbrake.Run(ctx, j.srcPath, j.dstPath, quality, rl, raw, func(p handbrake.Progress) {
			if !show {
				return
			}
			extra := "starting"
			if p.FPS > 0 {
				extra = fmt.Sprintf("%.0f fps %s %s", p.FPS, ui.g.sep, clock(p.ETA))
			}
			ui.progress(j.name, p.Percent, extra, false)
		})
	}

	// Copy and remux report no progress of their own, so poll the output
	// size. A remux comes out within a few percent of the source.
	done := make(chan struct{})
	var wg sync.WaitGroup
	if show && j.srcSize > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			t := time.NewTicker(250 * time.Millisecond)
			defer t.Stop()
			for {
				select {
				case <-done:
					return
				case <-t.C:
					fi, err := os.Stat(j.dstPath)
					if err != nil {
						continue
					}
					rate := float64(fi.Size()) / time.Since(start).Seconds()
					ui.progress(j.name, 100*float64(fi.Size())/float64(j.srcSize), human(int64(rate))+"/s", false)
				}
			}
		}()
	}

	var err error
	if j.action == "copy" {
		// Not cancellable: io.Copy uses copy_file_range, so a Ctrl-C lets the
		// copy finish and the loop stops before the next file.
		err = copyFile(j.srcPath, j.dstPath)
	} else {
		err = remuxToMKV(ctx, j.srcPath, j.dstPath, rl, raw)
	}
	close(done)
	wg.Wait()
	return err
}

// fixForcedSubs clears a bogus forced flag on the English subtitle track when
// the only English track is forced (header edit, no re-encode).
func fixForcedSubs(path string, rl *runLog) error {
	tracks, err := englishForcedTracksToClear(path)
	if err != nil {
		return fmt.Errorf("subtitle probe: %w", err)
	}
	if len(tracks) == 0 {
		return nil
	}
	rl.Printf("clearing forced flag on subtitle track(s) %v", tracks)
	return clearForcedFlags(path, tracks)
}

// failReason is the short text for a failed row; the full error is in the log.
func failReason(action string, err error) string {
	if action == "copy" {
		return "copy failed"
	}
	tool := "HandBrake"
	if action == "remux" {
		tool = "ffmpeg"
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ee.ExitCode() < 0 {
			return tool + " was killed"
		}
		return fmt.Sprintf("%s exited %d", tool, ee.ExitCode())
	}
	return tool + " didn't start"
}

// checkDependencies lists every missing tool at once, before any work.
func checkDependencies(ui *UI) {
	deps := []struct{ cmd, pkg string }{
		{"ffprobe", "ffmpeg"},
		{"ffmpeg", "ffmpeg"},
		{"handbrakecli", "handbrake-cli"},
		{"mkvpropedit", "mkvtoolnix-cli"},
	}
	var missing []string
	for _, d := range deps {
		if _, err := exec.LookPath(d.cmd); err != nil {
			missing = append(missing, fmt.Sprintf("%-13s (package: %s)", d.cmd, d.pkg))
		}
	}
	if len(missing) > 0 {
		ui.fatal("micromediamanager can't run until these are sorted:", missing...)
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}
