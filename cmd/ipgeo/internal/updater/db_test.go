package updater

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/config"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/downloader"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/sources"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/testdb"
)

// writeDB writes a minimal but genuinely valid database of the given type, so
// these tests exercise the real validator instead of a stub and do not depend on
// a downloaded database being present.
func writeDB(t *testing.T, path, sourceType string) {
	t.Helper()
	var data []byte
	switch sourceType {
	case "mmdb":
		data = testdb.MMDB()
	case "ipdb":
		data = testdb.IPDB()
	case "ip2location":
		data = testdb.IP2Location()
	default:
		t.Fatalf("writeDB: unsupported type %q", sourceType)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestSourceFileProblem_MissingFile(t *testing.T) {
	dir := t.TempDir()
	f := sources.File{Name: "x", SourceName: "x", Type: "mmdb", Path: filepath.Join(dir, "missing.mmdb")}
	missing, err := sourceFileProblem(context.Background(), f)
	if !missing {
		t.Fatal("sourceFileProblem() reported a missing file as present")
	}
	if err != nil {
		t.Fatalf("sourceFileProblem() = %v, want no error for a missing file", err)
	}
}

func TestSourceFileProblem_PoisonedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "poisoned.mmdb")
	if err := os.WriteFile(path, []byte("<html>Rate limited</html>"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	f := sources.File{Name: "x", SourceName: "x", Type: "mmdb", Path: path}
	if _, err := sourceFileProblem(context.Background(), f); err == nil {
		t.Fatal("a poisoned file was reported usable")
	}
}

func TestSourceFileProblem_RealDatabase(t *testing.T) {
	for _, sourceType := range []string{"mmdb", "ipdb", "ip2location"} {
		t.Run(sourceType, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "db")
			writeDB(t, path, sourceType)
			f := sources.File{Name: "x", SourceName: "x", Type: sourceType, Path: path}
			if _, err := sourceFileProblem(context.Background(), f); err != nil {
				t.Fatalf("a valid %s database was reported unusable: %v", sourceType, err)
			}
		})
	}
}

// TestSourceFileProblem_XDBCompanionUsesCompanionSlot covers the xdb case that a
// readiness check has to get right: the file is the IPv6 slot, so it must be
// validated as IPv6 even though nothing in its name says so.
func TestSourceFileProblem_XDBCompanionUsesCompanionSlot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secondary.xdb")
	if err := os.WriteFile(path, testdb.XDB(6), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	companion := sources.File{Name: "x (companion)", SourceName: "x", Type: "xdb", Path: path, Companion: true}
	if _, err := sourceFileProblem(context.Background(), companion); err != nil {
		t.Fatalf("a valid IPv6 companion was reported unusable: %v", err)
	}

	// The same file in the primary slot must not be considered usable.
	primary := sources.File{Name: "x", SourceName: "x", Type: "xdb", Path: path}
	if _, err := sourceFileProblem(context.Background(), primary); err == nil {
		t.Fatal("an IPv6 database was accepted as the IPv4 primary file")
	}
}

// TestEnsureSources_DegradesWhenASourceIsUsable drives the real repair path: one
// source is poisoned and its re-download fails, the other is healthy on disk.
// The run must continue and name the source it dropped, once.
func TestEnsureSources_DegradesWhenASourceIsUsable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)
	writeDB(t, filepath.Join(home, "city.mmdb"), "mmdb")
	if err := os.WriteFile(filepath.Join(home, "broken.mmdb"), []byte("<html>bad</html>"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	entries := []config.SourceEntry{
		{Name: "broken", Type: "mmdb", Filename: "broken.mmdb", URLs: []string{server.URL + "/broken.mmdb"}},
		{Name: "good", Type: "mmdb", Filename: "city.mmdb"},
	}

	var reported []string
	var loadErr error
	stderr := captureStderr(t, func() {
		reported, loadErr = EnsureSources(context.Background(), cfg, entries)
	})
	if loadErr != nil {
		t.Fatalf("EnsureSources() error = %v, want nil while a source is usable", loadErr)
	}
	if len(reported) != 1 || reported[0] != "broken" {
		t.Fatalf("reported = %v, want [broken]", reported)
	}
	if got := strings.Count(stderr, "source broken is unusable"); got != 1 {
		t.Fatalf("stderr mentions the broken source %d times, want once:\n%s", got, stderr)
	}
}

// TestEnsureSources_FailsWhenNothingIsUsable covers the fatal case and pins the
// error shape: it names every source and why it could not be used. The corrupt file
// is not downloaded, so there is no download failure to wrap here.
func TestEnsureSources_FailsWhenNothingIsUsable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "broken.mmdb"), []byte("<html>bad</html>"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	entries := []config.SourceEntry{
		{Name: "broken", Type: "mmdb", Filename: "broken.mmdb", URLs: []string{"https://no-such-host.invalid/b.mmdb"}},
	}

	var loadErr error
	stderr := captureStderr(t, func() {
		_, loadErr = EnsureSources(context.Background(), cfg, entries)
	})
	if loadErr == nil {
		t.Fatal("EnsureSources() error = nil, want failure when nothing is usable")
	}
	if !strings.Contains(loadErr.Error(), "broken") {
		t.Fatalf("error = %q, want it to name the source", loadErr)
	}
	if !strings.Contains(loadErr.Error(), "not a valid mmdb database") {
		t.Fatalf("error = %q, want it to give the reason", loadErr)
	}
	// A present but unreadable file is skipped, not re-downloaded, so the run must
	// not report a download at all.
	if strings.Contains(stderr, "Downloading missing source files") {
		t.Fatalf("a corrupt file was re-downloaded:\n%s", stderr)
	}
}

// TestEnsureSources_FailsWhenADownloadAlsoFails covers the combined fatal case: a
// file is missing (so it is downloaded) and the download fails, leaving nothing
// usable. The error must name both the reason and the download failure, without
// repeating the download prefix.
func TestEnsureSources_FailsWhenADownloadAlsoFails(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	entries := []config.SourceEntry{
		{Name: "broken", Type: "mmdb", Filename: "broken.mmdb", URLs: []string{server.URL + "/broken.mmdb", server.URL + "/broken-retry.mmdb"}},
	}

	var loadErr error
	captureStderr(t, func() {
		_, loadErr = EnsureSources(context.Background(), cfg, entries)
	})
	if loadErr == nil {
		t.Fatal("EnsureSources() error = nil, want failure when nothing is usable")
	}
	if !strings.Contains(loadErr.Error(), "download") {
		t.Fatalf("error = %q, want it to name the download failure", loadErr)
	}

	// One failure, stated once: the per-source causes already carry the download
	// error, so appending it again would print it twice. The marker appears once
	// per failed file, not once per attempted URL.
	const failureMarker = "download failed"
	if got := strings.Count(loadErr.Error(), failureMarker); got != 1 {
		t.Fatalf("%q appears %d times in the error, want once:\n%v", failureMarker, got, loadErr)
	}
}

// TestReportSources_CountsSourcesNotFiles pins that a source whose required
// companion is missing is not counted as usable. The companion is required for mmdb,
// whose reader queries it as a second database.
func TestReportSources_CountsSourcesNotFiles(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "city.mmdb")
	companion := filepath.Join(dir, "asn.mmdb")
	writeDB(t, primary, "mmdb")

	entries := []config.SourceEntry{{Name: "GeoLite2", Type: "mmdb"}}
	all := []sources.File{
		{Name: "GeoLite2", SourceName: "GeoLite2", Type: "mmdb", Path: primary, UsedForLookup: true},
		{Name: "GeoLite2 (companion)", SourceName: "GeoLite2", Type: "mmdb", Path: companion, Companion: true, UsedForLookup: true},
	}

	// Only the primary opened, so the source cannot serve lookups.
	usable, _ := reportSources(entries, all, map[string]string{companion: "file is missing"})
	if usable != 0 {
		t.Fatalf("usable = %d, want 0: the companion is required and missing, so the source cannot open", usable)
	}

	usable, _ = reportSources(entries, all, nil)
	if usable != 1 {
		t.Fatalf("usable = %d, want 1 when every required file is usable", usable)
	}
}

func TestSourceFileProblem_UnknownTypeSkipsValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "anything.bin")
	if err := os.WriteFile(path, []byte("not a database"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	f := sources.File{Name: "x", SourceName: "x", Type: "", Path: path}
	if _, err := sourceFileProblem(context.Background(), f); err != nil {
		t.Fatalf("a present file with no configured type was reported unusable: %v", err)
	}
}

// TestReportSources_NamesCannotBeConfused pins that files are attributed by
// SourceName, not by display name. Two sources may legally be named "X" and
// "X (companion)", which makes their companions' display names identical.
func TestReportSources_NamesCannotBeConfused(t *testing.T) {
	dir := t.TempDir()
	healthy := filepath.Join(dir, "healthy.mmdb")
	broken := filepath.Join(dir, "broken.mmdb")
	writeDB(t, healthy, "mmdb")

	entries := []config.SourceEntry{
		{Name: "X", Type: "mmdb"},
		{Name: "X (companion)", Type: "mmdb"},
	}
	all := []sources.File{
		{Name: "X", SourceName: "X", Type: "mmdb", Path: healthy, UsedForLookup: true},
		{Name: "X (companion)", SourceName: "X (companion)", Type: "mmdb", Path: broken, UsedForLookup: true},
	}

	var usable int
	stderr := captureStderr(t, func() {
		usable, _ = reportSources(entries, all, map[string]string{broken: "not a valid mmdb database"})
	})
	if usable != 1 {
		t.Fatalf("usable = %d, want 1: the source named %q is usable and its companion display "+
			"name belongs to a different source", usable, "X")
	}
	if !strings.Contains(stderr, "X (companion)") || strings.Contains(stderr, "source X is") {
		t.Fatalf("stderr attributed the failure to the wrong source:\n%s", stderr)
	}
}

// TestProcessFiles_RefusesUnvalidatedDownload pins the fail-closed branch:
// ValidateFileSlot treats an empty type as "nothing to check", so the production path
// must refuse it rather than silently disable validation. The refusal happens before
// any downloader is built, so no network access occurs.
func TestProcessFiles_RefusesUnvalidatedDownload(t *testing.T) {
	cfg := &config.Config{}
	files := []sources.File{
		{Name: "knowntype", SourceName: "knowntype", Type: "mmdb", Path: filepath.Join(t.TempDir(), "a.mmdb")},
		{Name: "forgotten", SourceName: "forgotten", Type: "", Path: filepath.Join(t.TempDir(), "b.mmdb")},
	}

	err := processFiles(context.Background(), cfg, files)
	if err == nil {
		t.Fatal("processFiles() error = nil, want a refusal for the file with no type")
	}
	if !strings.Contains(err.Error(), "no configured type") {
		t.Fatalf("error = %q, want it to name the missing type", err)
	}
	if !strings.Contains(err.Error(), "forgotten") {
		t.Fatalf("error = %q, want it to name the offending source", err)
	}
	if strings.Contains(err.Error(), "knowntype") {
		t.Fatalf("error = %q, want it to name the source that is actually misconfigured", err)
	}
}

// TestReportSources_CompanionOfAnIgnoringType covers a companion the reader never
// reads: a corrupt one must not make its source unusable, but it is still reported,
// because silently ignoring a configured file is how a user comes to believe it works.
func TestReportSources_CompanionOfAnIgnoringType(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "city.ipdb")
	companion := filepath.Join(dir, "asn.ipdb")
	writeDB(t, primary, "ipdb")

	entries := []config.SourceEntry{{Name: "ipip", Type: "ipdb"}}
	all := []sources.File{
		{Name: "ipip", SourceName: "ipip", Type: "ipdb", Path: primary, UsedForLookup: true},
		{Name: "ipip (companion)", SourceName: "ipip", Type: "ipdb", Path: companion, Companion: true, UsedForLookup: false},
	}

	var usable int
	stderr := captureStderr(t, func() {
		// The cause text is what validation produces, which already names the file.
		usable, _ = reportSources(entries, all, map[string]string{companion: "asn.ipdb is not a valid ipdb database: IP Database file size error."})
	})
	if usable != 1 {
		t.Fatalf("usable = %d, want 1: the primary is valid and lookups never open the companion", usable)
	}
	if strings.Contains(stderr, "will be skipped") {
		t.Fatalf("the source was reported as skipped while lookups still use it:\n%s", stderr)
	}
	if !strings.Contains(stderr, "asn.ipdb") {
		t.Fatalf("the unusable companion was not reported at all:\n%s", stderr)
	}
}

// TestEnsureSources_UninspectedSourceDoesNotDisableTheRun covers a stat failure that
// is not "absent": one unreadable directory must not disable a run that has a healthy
// second source, regardless of configuration order. It asserts the decision
// EnsureSources makes, not the download plumbing.
func TestEnsureSources_UninspectedSourceDoesNotDisableTheRun(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions, so the failure cannot be provoked")
	}

	for _, order := range []string{"locked first", "locked last"} {
		t.Run(order, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("IPGEO_HOME", home)

			lockedDir := filepath.Join(home, "locked")
			if err := os.MkdirAll(lockedDir, 0o755); err != nil {
				t.Fatalf("mkdir locked: %v", err)
			}
			writeDB(t, filepath.Join(home, "city.mmdb"), "mmdb")

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			}))
			defer server.Close()

			locked := config.SourceEntry{
				Name:     "locked",
				Type:     "mmdb",
				Filename: "locked/city.mmdb",
				URLs:     []string{server.URL + "/city.mmdb"},
			}
			healthy := config.SourceEntry{
				Name:     "healthy",
				Type:     "mmdb",
				Filename: "city.mmdb",
				URLs:     []string{server.URL + "/city.mmdb"},
			}
			entries := []config.SourceEntry{locked, healthy}
			if order == "locked last" {
				entries = []config.SourceEntry{healthy, locked}
			}

			if err := os.Chmod(lockedDir, 0o000); err != nil {
				t.Fatalf("chmod locked: %v", err)
			}
			t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o755) })

			cfg, err := config.Load()
			if err != nil {
				t.Fatalf("config.Load(): %v", err)
			}

			var loadErr error
			stderr := captureStderr(t, func() {
				_, loadErr = EnsureSources(context.Background(), cfg, entries)
			})
			if loadErr != nil {
				t.Fatalf("EnsureSources() error = %v, want nil: another source is healthy", loadErr)
			}
			if !strings.Contains(stderr, "locked") {
				t.Fatalf("stderr does not name the unusable source: %q", stderr)
			}
		})
	}
}

// TestEnsureSources_ReportsAnUnusedFileEvenWhenTheSourceIsBlocked pins that an unused
// file's cause is reported alongside a blocking one. The outcome is unchanged either
// way, but a configured file that is broken is something the user asked to be told
// about, and `ipgeo update` is what repairs it.
func TestEnsureSources_ReportsAnUnusedFileEvenWhenTheSourceIsBlocked(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)

	// A corrupt primary blocks the source; an absent companion is a file lookups
	// never open for ipdb, so it is the unused cause.
	if err := os.WriteFile(filepath.Join(home, "city.ipdb"), []byte("corrupt"), 0o644); err != nil {
		t.Fatalf("write city: %v", err)
	}

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	entries := []config.SourceEntry{{
		Name:              "ipip",
		Type:              "ipdb",
		Filename:          "city.ipdb",
		URLs:              []string{"https://no-such-host.invalid/c.ipdb"},
		CompanionFilename: "asn.ipdb",
		CompanionURLs:     []string{"https://no-such-host.invalid/asn.ipdb"},
	}}

	var loadErr error
	stderr := captureStderr(t, func() {
		_, loadErr = EnsureSources(context.Background(), cfg, entries)
	})
	if loadErr == nil {
		t.Fatal("EnsureSources() error = nil, want failure: the only source is blocked")
	}

	// The blocking cause is reported, as before.
	if !strings.Contains(stderr, "not a valid ipdb database") {
		t.Fatalf("stderr does not name the blocking cause:\n%s", stderr)
	}
	// The unused file's cause must appear too, not be swallowed by the early return.
	if !strings.Contains(stderr, "asn.ipdb") {
		t.Fatalf("the unused file's cause was dropped when the source was blocked:\n%s", stderr)
	}
}

// TestEnsureSources_DoesNotDownloadAFileLookupsNeverOpen covers the absent companion:
// a lookup must not wait on the network for a file it has decided not to use. The
// seam counts downloads rather than measuring wall time.
func TestEnsureSources_DoesNotDownloadAFileLookupsNeverOpen(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)
	writeDB(t, filepath.Join(home, "city.ipdb"), "ipdb")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	entries := []config.SourceEntry{{
		Name:              "ipip",
		Type:              "ipdb",
		Filename:          "city.ipdb",
		URLs:              []string{"https://no-such-host.invalid/c.ipdb"},
		CompanionFilename: "asn.ipdb",
		CompanionURLs:     []string{"https://no-such-host.invalid/asn.ipdb"},
	}}

	var loadErr error
	stderr := captureStderr(t, func() {
		_, loadErr = EnsureSources(context.Background(), cfg, entries)
	})
	if loadErr != nil {
		t.Fatalf("EnsureSources() error = %v, want success: the primary is usable", loadErr)
	}
	// No download at all: the only missing file is the companion, and lookups never
	// open it.
	if strings.Contains(stderr, "Downloading missing source files") {
		t.Fatalf("a missing file lookups never open was downloaded:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(home, "asn.ipdb")); !os.IsNotExist(err) {
		t.Fatalf("a file was created for a companion lookups never read: %v", err)
	}
	// A configured file that is absent is still reported, because the user should
	// know about it.
	if !strings.Contains(stderr, "asn.ipdb") {
		t.Fatalf("the absent companion was not reported:\n%s", stderr)
	}
}

// TestEnsureSources_DownloadsAMissingFileLookupsOpen is the other half: a missing
// primary file is how a fresh install gets its database, so it must still be fetched.
func TestEnsureSources_DownloadsAMissingFileLookupsOpen(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(testdb.MMDB())
	}))
	defer server.Close()

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	entries := []config.SourceEntry{{
		Name:     "GeoLite2",
		Type:     "mmdb",
		Filename: "city.mmdb",
		URLs:     []string{server.URL + "/city.mmdb"},
	}}

	var loadErr error
	captureStderr(t, func() {
		_, loadErr = EnsureSources(context.Background(), cfg, entries)
	})
	if loadErr != nil {
		t.Fatalf("EnsureSources() error = %v, want success after downloading the primary", loadErr)
	}
	if _, err := os.Stat(filepath.Join(home, "city.mmdb")); err != nil {
		t.Fatalf("a missing file lookups open was not downloaded: %v", err)
	}
}

// captureStderr redirects os.Stderr around fn. Warnings are written there, so this
// is how a test observes what the user is told.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()

	orig := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w

	fn()

	_ = w.Close()
	os.Stderr = orig

	out, _ := io.ReadAll(r)
	_ = r.Close()
	return string(out)
}

// TestEnsureSources_ValidatesEachFileOnce pins that a run opens each file once. The
// seam counts opens, so the assertion is about work performed rather than a message.
// For ipdb, whose reader reads the whole file into memory, a repeat is a full read of
// a large database for an answer already known.
func TestEnsureSources_ValidatesEachFileOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)
	writeDB(t, filepath.Join(home, "good1.mmdb"), "mmdb")
	writeDB(t, filepath.Join(home, "good2.mmdb"), "mmdb")
	if err := os.WriteFile(filepath.Join(home, "broken.mmdb"), []byte("<html>bad</html>"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	entries := []config.SourceEntry{
		{Name: "good1", Type: "mmdb", Filename: "good1.mmdb"},
		{Name: "good2", Type: "mmdb", Filename: "good2.mmdb"},
		{Name: "broken", Type: "mmdb", Filename: "broken.mmdb", URLs: []string{server.URL + "/broken.mmdb"}},
	}

	orig := validateFileSlot
	t.Cleanup(func() { validateFileSlot = orig })
	opens := make(map[string]int)
	validateFileSlot = func(ctx context.Context, sourceType string, slot downloader.Slot, path, name string) error {
		opens[path]++
		return orig(ctx, sourceType, slot, path, name)
	}

	captureStderr(t, func() {
		if _, err := EnsureSources(context.Background(), cfg, entries); err != nil {
			t.Fatalf("EnsureSources() error = %v, want a degraded run", err)
		}
	})

	for _, name := range []string{"good1.mmdb", "good2.mmdb", "broken.mmdb"} {
		path := filepath.Join(home, name)
		if got := opens[path]; got != 1 {
			t.Fatalf("%s was opened %d times, want exactly 1: the first pass verdict "+
				"should be reused on the degraded path", name, got)
		}
	}
}

// TestUpdateAll_FailsWhenOneDownloadFails pins the deliberate divergence between
// `ipgeo update` and a lookup: a lookup degrades to the sources it can open, but an
// explicit refresh reports the incomplete result. Without this test the two policies
// look like an oversight.
func TestUpdateAll_FailsWhenOneDownloadFails(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)
	writeDB(t, filepath.Join(home, "good.mmdb"), "mmdb")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/good.mmdb" {
			_, _ = w.Write(testdb.MMDB())
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	cfg.Sources = []config.SourceEntry{
		{Name: "good", Type: "mmdb", Filename: "good.mmdb", URLs: []string{server.URL + "/good.mmdb"}},
		{Name: "broken", Type: "mmdb", Filename: "broken.mmdb", URLs: []string{server.URL + "/broken.mmdb"}},
	}

	var updateErr error
	captureStderr(t, func() {
		updateErr = UpdateAll(context.Background(), cfg)
	})
	if updateErr == nil {
		t.Fatal("UpdateAll() error = nil, want a failure: the refresh did not update every file")
	}
	if !strings.Contains(updateErr.Error(), "broken") {
		t.Fatalf("error = %q, want it to name the file that failed", updateErr)
	}
}

// TestEnsureSources_PartialDownloadKeepsTheFileThatLanded pins the inference that
// makes a partly successful batch usable: a file the downloader does not name in
// FileErrors was replaced successfully, so the run continues.
func TestEnsureSources_PartialDownloadKeepsTheFileThatLanded(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a.mmdb" {
			_, _ = w.Write(testdb.MMDB())
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	entries := []config.SourceEntry{
		{Name: "a", Type: "mmdb", Filename: "a.mmdb", URLs: []string{server.URL + "/a.mmdb"}},
		{Name: "b", Type: "mmdb", Filename: "b.mmdb", URLs: []string{server.URL + "/b.mmdb"}},
	}

	var loadErr error
	stderr := captureStderr(t, func() {
		_, loadErr = EnsureSources(context.Background(), cfg, entries)
	})
	if loadErr != nil {
		t.Fatalf("EnsureSources() error = %v, want a degraded run: a.mmdb downloaded successfully", loadErr)
	}
	if _, statErr := os.Stat(filepath.Join(home, "a.mmdb")); statErr != nil {
		t.Fatalf("the file that downloaded successfully is missing: %v", statErr)
	}
	if strings.Contains(stderr, "source a is unusable") {
		t.Fatalf("the source that downloaded successfully was reported unusable:\n%s", stderr)
	}
	if !strings.Contains(stderr, "source b is unusable") {
		t.Fatalf("the source whose download failed was not reported:\n%s", stderr)
	}
}

// TestRecordDownloadFailures_AttributesOnlyNamedFiles pins the two halves of that
// inference: a named file is marked failed, an unnamed one is left alone, and an
// unattributable failure marks every attempted file.
func TestRecordDownloadFailures_AttributesOnlyNamedFiles(t *testing.T) {
	a := sources.File{Name: "a", Path: "/a.mmdb"}
	b := sources.File{Name: "b", Path: "/b.mmdb"}

	t.Run("attributed", func(t *testing.T) {
		unusable := map[string]string{}
		recordDownloadFailures(unusable, []sources.File{a, b}, downloader.FileErrors{
			{Name: "b", Path: "/b.mmdb", Err: errors.New("HTTP 500")},
		})
		if _, bad := unusable["/a.mmdb"]; bad {
			t.Fatal("an unnamed file was marked unusable; it was replaced successfully")
		}
		if !strings.Contains(unusable["/b.mmdb"], "HTTP 500") {
			t.Fatalf("the named file's cause = %q, want the download error", unusable["/b.mmdb"])
		}
	})

	t.Run("unattributed", func(t *testing.T) {
		unusable := map[string]string{}
		recordDownloadFailures(unusable, []sources.File{a, b}, errors.New("no URLs provided"))
		for _, path := range []string{"/a.mmdb", "/b.mmdb"} {
			if !strings.Contains(unusable[path], "no URLs provided") {
				t.Fatalf("%s cause = %q, want the aggregate failure: nothing may be assumed repaired", path, unusable[path])
			}
		}
	})
}
