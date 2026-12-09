// Package updater ensures source files are present, usable, and refreshed.
package updater

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/config"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/downloader"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/sources"
)

func newDownloader(cfg *config.Config) *downloader.Downloader {
	d := downloader.New(&downloader.Config{
		Timeout:      cfg.HTTPTimeout(),
		RetryWaitMin: cfg.HTTPRetryWaitMin(),
		RetryWaitMax: cfg.HTTPRetryWaitMax(),
		RetryMax:     cfg.HTTPRetryMax(),
	})
	return d
}

// errNoUsableSources reports that no configured source can serve lookups. It is
// distinct from the library's ErrNoUsableSources, which is about creators failing
// to build.
var errNoUsableSources = errors.New("no usable sources")

// EnsureSources makes sure every configured source file is present and usable. A
// missing file is downloaded only when the lookup path opens it; a missing
// companion the reader never reads is reported instead of fetched. A file that
// exists but cannot be opened is reported and skipped without touching the
// network, because repairing it is `ipgeo update`'s job and a lookup must not
// wait on a download to answer.
//
// A source that cannot be used is reported as a warning and left out, so one bad
// database narrows the fallback chain instead of disabling the tool. An error is
// returned only when no source can be used. The returned names are the sources
// already reported, so the caller does not warn about them again.
func EnsureSources(ctx context.Context, cfg *config.Config, entries []config.SourceEntry) ([]string, error) {
	files := sources.Files(entries, cfg.SourcePath)

	// unusable is the single record of which files cannot serve lookups and why, so
	// each file is inspected once: for ipdb that open is a full read of a large file.
	unusable := make(map[string]string, len(files))
	var missing []sources.File
	for _, f := range files {
		absent, err := sourceFileProblem(ctx, f)
		if err != nil {
			unusable[f.Path] = err.Error()
			continue
		}
		if !absent {
			continue
		}
		// An absent file is downloaded only when the lookup path will open it:
		// fetching one it never opens costs the full http.timeout on every run for
		// contents that are discarded.
		if !f.UsedForLookup {
			unusable[f.Path] = filepath.Base(f.Path) + " is missing"
			continue
		}
		missing = append(missing, f)
	}

	var downloadErr error
	if len(missing) > 0 {
		fmt.Fprintf(os.Stderr, "Downloading missing source files...\n")
		downloadErr = processFiles(ctx, cfg, missing)
		if downloadErr != nil {
			recordDownloadFailures(unusable, missing, downloadErr)
		}
	}

	usable, unusableSources := reportSources(entries, files, unusable)
	if usable == 0 {
		return nil, noUsableSourcesError(unusableSources)
	}
	if len(unusableSources) > 0 {
		fmt.Fprintf(os.Stderr, "warning: continuing with %d usable source(s)\n", usable)
	}
	return sourceNames(unusableSources), nil
}

// noUsableSourcesError names every source and why it could not be used. It does not
// append the download error: each cause already carries it.
func noUsableSourcesError(unusableSources []unusableSource) error {
	if len(unusableSources) == 0 {
		return fmt.Errorf("%w: no sources are configured", errNoUsableSources)
	}
	var b strings.Builder
	for i, s := range unusableSources {
		if i > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%s (%s)", s.Name, strings.Join(s.Causes, "; "))
	}
	return fmt.Errorf("%w: %s", errNoUsableSources, b.String())
}

// unusableSource is one source that cannot serve lookups, with every reason found.
type unusableSource struct {
	Name   string
	Causes []string
}

func sourceNames(unusableSources []unusableSource) []string {
	names := make([]string, len(unusableSources))
	for i, s := range unusableSources {
		names[i] = s.Name
	}
	return names
}

// recordDownloadFailures marks the files a failed download left unusable. A file the
// downloader does not name was replaced by a download it validated itself; a failure
// that names no file cannot be attributed, so every attempted file is assumed
// unusable.
func recordDownloadFailures(unusable map[string]string, attempted []sources.File, downloadErr error) {
	perFile, attributed := downloadFailuresByPath(downloadErr)
	for _, f := range attempted {
		if err, failed := perFile[f.Path]; failed {
			unusable[f.Path] = "download failed: " + err.Error()
			continue
		}
		if !attributed {
			unusable[f.Path] = "download failed: " + downloadErr.Error()
		}
	}
}

// reportSources prints what the user needs to know about each configured source and
// returns how many remain usable, plus the ones that cannot be used. One line per
// source is deliberate: a file lookups never open is still reported, because silently
// ignoring a configured file is how a user comes to believe it works.
func reportSources(entries []config.SourceEntry, files []sources.File, unusable map[string]string) (usable int, unusableSources []unusableSource) {
	for _, entry := range entries {
		var blocking, unused []string
		for _, f := range files {
			// Match the configured name, not the display name: the display name of one
			// source's companion can equal another source's name.
			if f.SourceName != entry.Name {
				continue
			}
			cause, bad := unusable[f.Path]
			if !bad {
				continue
			}
			if f.UsedForLookup {
				blocking = append(blocking, cause)
				continue
			}
			// The cause already names the file, so prefixing it with the display
			// name would say it twice.
			unused = append(unused, cause)
		}

		if len(blocking) > 0 {
			// An unused file's cause is reported alongside the blocking one: it cannot
			// change the outcome, but a configured file that is broken is something the
			// user asked to be told about.
			causes := append(append([]string{}, blocking...), unused...)
			unusableSources = append(unusableSources, unusableSource{Name: entry.Name, Causes: causes})
			fmt.Fprintf(os.Stderr, "warning: source %s is unusable (%s); it will be skipped\n", entry.Name, strings.Join(causes, "; "))
			continue
		}

		usable++
		if len(unused) > 0 {
			fmt.Fprintf(os.Stderr, "warning: %s; lookups for source %s do not read it\n", strings.Join(unused, "; "), entry.Name)
		}
	}
	return usable, unusableSources
}

// downloadFailuresByPath attributes a download failure to individual files. A
// failure that names no file leaves every attempted file unattributed.
func downloadFailuresByPath(err error) (map[string]error, bool) {
	var fileErrs downloader.FileErrors
	if !errors.As(err, &fileErrs) {
		return nil, false
	}
	failed := make(map[string]error, len(fileErrs))
	for _, fe := range fileErrs {
		failed[fe.Path] = fe.Err
	}
	return failed, true
}

// sourceFileProblem reports why a configured file cannot serve lookups, and whether
// it is simply absent. The two answers are a pair rather than a sentinel error
// because the caller acts on them differently: an absent file may be downloaded, an
// unusable one may not.
func sourceFileProblem(ctx context.Context, f sources.File) (missing bool, err error) {
	if _, statErr := os.Stat(f.Path); statErr != nil {
		if os.IsNotExist(statErr) {
			return true, nil
		}
		// A file whose status cannot be read is no more usable than a missing one, but
		// it cannot be replaced either: a permission error on its directory would fail
		// the write too.
		return false, fmt.Errorf("cannot be inspected: %w", statErr)
	}
	// A file that exists but cannot be opened is as unusable as a missing one, and
	// it is named as such rather than left to fail later at Open. Repairing it is
	// `ipgeo update`'s job: a lookup reads what is on disk and does not download.
	return false, validateSourceFile(ctx, f)
}

// validateFileSlot is a seam so a test can count how often a run opens a file.
var validateFileSlot = downloader.ValidateFileSlot

// validateSourceFile opens the file in the slot the lookup path will use for it.
func validateSourceFile(ctx context.Context, f sources.File) error {
	slot := downloader.SlotPrimary
	if f.Companion {
		slot = downloader.SlotCompanion
	}
	return validateFileSlot(ctx, f.Type, slot, f.Path, filepath.Base(f.Path))
}

// UpdateAll refreshes every configured source file and fails when any download
// fails, even if other sources are still usable. That is deliberately stricter than
// the lookup path, which degrades: an explicit refresh that reported success while a
// file stayed at its old contents would hide an incomplete refresh.
func UpdateAll(ctx context.Context, cfg *config.Config) error {
	files := sources.Files(cfg.Sources, cfg.SourcePath)
	fmt.Fprintf(os.Stderr, "Updating all source files...\n")
	return processFiles(ctx, cfg, files)
}

func processFiles(ctx context.Context, cfg *config.Config, files []sources.File) error {
	// Every file the CLI downloads came from a configured entry, so its type is
	// always known. Failing here keeps a forgotten type from switching download
	// validation off.
	for _, f := range files {
		if f.Type == "" {
			return fmt.Errorf("source %s has no configured type, refusing to download it unvalidated", f.Name)
		}
	}

	now := time.Now().UTC()
	r := strings.NewReplacer("{YEAR}", now.Format("2006"), "{MONTH}", now.Format("01"))

	specs := make([]downloader.FileSpec, len(files))
	for i, f := range files {
		specs[i] = downloader.FileSpec{
			Name:           f.Name,
			Type:           f.Type,
			Slot:           downloader.SlotPrimary,
			Path:           f.Path,
			URLs:           f.URLs,
			AutoDecompress: true,
		}
		if f.Companion {
			specs[i].Slot = downloader.SlotCompanion
		}
		specs[i].URLs = make([]string, len(f.URLs))
		for j, u := range f.URLs {
			specs[i].URLs[j] = r.Replace(u)
		}
	}

	d := newDownloader(cfg)
	return d.DownloadFiles(ctx, specs)
}
