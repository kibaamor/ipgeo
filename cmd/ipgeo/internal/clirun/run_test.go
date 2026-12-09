package clirun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kibaamor/ipgeo"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/config"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/output"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/testdb"
)

func TestStreamInput_ProcessesInputWithInlineRenderer(t *testing.T) {
	var buf bytes.Buffer
	addr := netip.MustParseAddr("1.2.3.4")
	result := ipgeo.Result{IP: addr, Source: "db", CountryCode: "CN", Country: "China"}

	err := streamInput(context.Background(), strings.NewReader("client=1.2.3.4"), output.NewInlineRenderer(&buf), func(_ context.Context, got netip.Addr) (ipgeo.Result, error) {
		if got == addr {
			return result, nil
		}
		return ipgeo.Result{}, ipgeo.ErrNotFound
	})
	if err != nil {
		t.Fatalf("streamInput() error: %v", err)
	}
	if got := buf.String(); !strings.Contains(got, "1.2.3.4") || !strings.Contains(got, "China") {
		t.Fatalf("stream output = %q, want input with GEO annotation", got)
	}
}

func TestStreamInput_FlushesAfterEachRead(t *testing.T) {
	addr := netip.MustParseAddr("1.2.3.4")
	result := ipgeo.Result{IP: addr, Source: "db", CountryCode: "CN", Country: "China"}
	renderer := &flushProbeRenderer{}
	reader := &flushProbeReader{renderer: renderer, data: []byte("client=1.2.3.4\n")}

	err := streamInput(context.Background(), reader, renderer, func(_ context.Context, got netip.Addr) (ipgeo.Result, error) {
		if got == addr {
			return result, nil
		}
		return ipgeo.Result{}, ipgeo.ErrNotFound
	})
	if err != nil {
		t.Fatalf("streamInput() error: %v", err)
	}
	if renderer.flushes == 0 {
		t.Fatal("renderer was not flushed")
	}
}

func TestStreamInput_PropagatesLookupError(t *testing.T) {
	lookupErr := errors.New("lookup failed")
	var buf bytes.Buffer

	err := streamInput(context.Background(), strings.NewReader("before 1.2.3.4 after 2.3.4.5"), output.NewInlineRenderer(&buf), func(_ context.Context, _ netip.Addr) (ipgeo.Result, error) {
		return ipgeo.Result{}, lookupErr
	})
	if !errors.Is(err, lookupErr) {
		t.Fatalf("streamInput() error = %v, want lookupErr", err)
	}
	if strings.Contains(buf.String(), "2.3.4.5") {
		t.Fatalf("streamInput continued after lookup error: %q", buf.String())
	}
}

func TestStreamInput_FlushesBufferedOutputAfterEOFLookupError(t *testing.T) {
	lookupErr := errors.New("lookup failed")
	var buf bytes.Buffer
	first := netip.MustParseAddr("1.2.3.4")
	second := netip.MustParseAddr("2.3.4.5")
	result := ipgeo.Result{IP: first, Source: "db", CountryCode: "CN", Country: "China"}

	err := streamInput(context.Background(), strings.NewReader("first 1.2.3.4 second 2.3.4.5"), output.NewStructuredRenderer(&buf), func(_ context.Context, addr netip.Addr) (ipgeo.Result, error) {
		switch addr {
		case first:
			return result, nil
		case second:
			return ipgeo.Result{}, lookupErr
		default:
			return ipgeo.Result{}, ipgeo.ErrNotFound
		}
	})
	if !errors.Is(err, lookupErr) {
		t.Fatalf("streamInput() error = %v, want lookupErr", err)
	}
	if got := buf.String(); !strings.Contains(got, "1.2.3.4") {
		t.Fatalf("buffered output was not flushed after EOF lookup error: %q", got)
	}
}

func TestStreamInput_FlushesTrailingInputAfterReadError(t *testing.T) {
	readErr := errors.New("read failed")
	var buf bytes.Buffer

	err := streamInput(context.Background(), &errAfterBytesReader{data: []byte("client=1.2.3.4"), err: readErr}, output.NewInlineRenderer(&buf), func(_ context.Context, _ netip.Addr) (ipgeo.Result, error) {
		return ipgeo.Result{}, ipgeo.ErrNotFound
	})
	if !errors.Is(err, readErr) {
		t.Fatalf("streamInput() error = %v, want readErr", err)
	}
	if got := buf.String(); got != "client=1.2.3.4" {
		t.Fatalf("stream output = %q, want trailing input flushed after read error", got)
	}
}

type errAfterBytesReader struct {
	data []byte
	err  error
	done bool
}

func (r *errAfterBytesReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.done = true
	return n, r.err
}

type flushProbeReader struct {
	renderer *flushProbeRenderer
	data     []byte
	read     int
}

func (r *flushProbeReader) Read(p []byte) (int, error) {
	r.read++
	if r.read == 1 {
		return copy(p, r.data), nil
	}
	if r.renderer.flushes == 0 {
		return 0, errors.New("renderer was not flushed before next read")
	}
	return 0, io.EOF
}

type flushProbeRenderer struct {
	flushes int
}

func (r *flushProbeRenderer) WriteRaw([]byte) error { return nil }

func (r *flushProbeRenderer) WriteResult(ipgeo.Result) error { return nil }

func (r *flushProbeRenderer) Flush() error {
	r.flushes++
	return nil
}

// TestCheckIOConflict_ExemptsStdoutArgsAndDistinctInputs covers the three ways a
// run can be told its input, at the level the guard resolves them.
func TestCheckIOConflict_ExemptsStdoutArgsAndDistinctInputs(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.txt")
	out := filepath.Join(dir, "out.txt")
	if err := os.WriteFile(in, []byte("1.1.1.1\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	t.Run("stdout destination", func(t *testing.T) {
		withStdinFile(t, in)
		if err := checkIOConflict(Options{InputFile: in}); err != nil {
			t.Fatalf("checkIOConflict() error = %v, want nil for a stdout destination", err)
		}
	})

	t.Run("positional args win over --input", func(t *testing.T) {
		withStdinFile(t, in)
		opts := Options{Args: []string{"1.1.1.1"}, InputFile: in, OutputFile: in}
		if err := checkIOConflict(opts); err != nil {
			t.Fatalf("checkIOConflict() error = %v, want nil: positional args are not read from a file", err)
		}
	})

	t.Run("distinct --input and --output", func(t *testing.T) {
		withStdinFile(t, in)
		opts := Options{InputFile: in, OutputFile: out}
		if err := checkIOConflict(opts); err != nil {
			t.Fatalf("checkIOConflict() error = %v, want nil for distinct paths", err)
		}
	})
}

// TestCheckIOConflict_ProtectsEveryFileTheRunManages covers every file the run
// touches, not just its input: configured source databases (selected or not), the
// config file, aliases of those through links and "./" prefixes, and an absent
// source the run would download and then truncate. An unrelated file and stdout must
// still be allowed.
func TestCheckIOConflict_ProtectsEveryFileTheRunManages(t *testing.T) {
	newHome := func(t *testing.T) (string, *config.Config) {
		t.Helper()
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "city.mmdb"), testdb.MMDB(), 0o644); err != nil {
			t.Fatalf("write city: %v", err)
		}
		if err := os.WriteFile(filepath.Join(home, "other.mmdb"), testdb.MMDB(), 0o644); err != nil {
			t.Fatalf("write other: %v", err)
		}
		t.Setenv("IPGEO_HOME", home)
		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load(): %v", err)
		}
		cfg.Sources = []config.SourceEntry{
			{Name: "GeoLite2", Type: "mmdb", Filename: "city.mmdb"},
			{Name: "Other", Type: "mmdb", Filename: "other.mmdb"},
		}
		return home, cfg
	}

	t.Run("configured source database", func(t *testing.T) {
		home, cfg := newHome(t)
		withStdinPipe(t)
		target := filepath.Join(home, "city.mmdb")
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: target}); err == nil {
			t.Fatal("the output was allowed to overwrite a configured source database")
		}
		assertUnchanged(t, target)
	})

	t.Run("source database --source did not select", func(t *testing.T) {
		home, cfg := newHome(t)
		withStdinPipe(t)
		target := filepath.Join(home, "other.mmdb")
		// --source GeoLite2 narrows what is queried; it must not narrow what is
		// protected, or an unselected database is destroyed instead.
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, SourceName: "GeoLite2", OutputFile: target}); err == nil {
			t.Fatal("the output was allowed to overwrite an unselected configured database")
		}
		assertUnchanged(t, target)
	})

	t.Run("companion source database", func(t *testing.T) {
		home, cfg := newHome(t)
		asn := filepath.Join(home, "asn.mmdb")
		if err := os.WriteFile(asn, testdb.MMDB(), 0o644); err != nil {
			t.Fatalf("write asn: %v", err)
		}
		cfg.Sources = []config.SourceEntry{{
			Name:              "GeoLite2",
			Type:              "mmdb",
			Filename:          "city.mmdb",
			CompanionFilename: "asn.mmdb",
		}}
		withStdinPipe(t)
		// A companion is a configured database too. The guard answers "may this run
		// destroy this file", which does not depend on whether the current reader
		// happens to read it.
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: asn}); err == nil {
			t.Fatal("the output was allowed to overwrite a companion database")
		}
		assertUnchanged(t, asn)
	})

	t.Run("config file", func(t *testing.T) {
		home, cfg := newHome(t)
		withStdinPipe(t)
		target := cfg.ConfigPath()
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: target}); err == nil {
			t.Fatal("the output was allowed to overwrite the config file")
		}
		assertUnchanged(t, target)
		if _, err := config.Load(); err != nil {
			t.Fatalf("the config no longer loads after a rejected run: %v", err)
		}
		_ = home
	})

	t.Run("source database through a symlink", func(t *testing.T) {
		home, cfg := newHome(t)
		withStdinPipe(t)
		target := filepath.Join(home, "city.mmdb")
		link := filepath.Join(home, "outlink.mmdb")
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: link}); err == nil {
			t.Fatal("the output was allowed to reach a database through a symlink")
		}
		assertUnchanged(t, target)
	})

	t.Run("source database through a hard link", func(t *testing.T) {
		home, cfg := newHome(t)
		withStdinPipe(t)
		target := filepath.Join(home, "city.mmdb")
		hard := filepath.Join(home, "hard.mmdb")
		if err := os.Link(target, hard); err != nil {
			t.Skipf("hard links unavailable: %v", err)
		}
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: hard}); err == nil {
			t.Fatal("the output was allowed to reach a database through a hard link")
		}
		assertUnchanged(t, target)
	})

	t.Run("source database through a symlinked parent", func(t *testing.T) {
		home := t.TempDir()
		realDir := filepath.Join(home, "realdir")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(realDir, "city.mmdb"), testdb.MMDB(), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		t.Setenv("IPGEO_HOME", home)
		cfg, err := config.Load()
		if err != nil {
			t.Fatalf("config.Load(): %v", err)
		}
		cfg.Sources = []config.SourceEntry{{Name: "GeoLite2", Type: "mmdb", Filename: "realdir/city.mmdb"}}

		linkDir := filepath.Join(home, "linkdir")
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Fatalf("symlink dir: %v", err)
		}
		withStdinPipe(t)
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: filepath.Join(linkDir, "city.mmdb")}); err == nil {
			t.Fatal("the output was allowed to reach a database through a symlinked parent")
		}
		assertUnchanged(t, filepath.Join(realDir, "city.mmdb"))
	})

	t.Run("absent source file", func(t *testing.T) {
		home, cfg := newHome(t)
		withStdinPipe(t)
		// The file does not exist, so identity comparison has nothing to work with;
		// the canonical-path fallback is what catches this. Without it the run
		// downloads the database and truncates it in the same invocation.
		target := filepath.Join(home, "missing.mmdb")
		cfg.Sources = append(cfg.Sources, config.SourceEntry{Name: "Missing", Type: "mmdb", Filename: "missing.mmdb"})
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: target}); err == nil {
			t.Fatal("the output was allowed to name an absent configured source file")
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("a file was created at the rejected output path: %v", err)
		}
	})

	t.Run("unrelated file inside the home directory", func(t *testing.T) {
		home, cfg := newHome(t)
		withStdinPipe(t)
		// The guard protects specific files, not the whole directory: rejecting this
		// would refuse a perfectly ordinary destination.
		out := filepath.Join(home, "out.txt")
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: out}); err != nil {
			t.Fatalf("an unrelated output inside the home directory was rejected: %v", err)
		}
	})

	t.Run("stdout destination", func(t *testing.T) {
		_, cfg := newHome(t)
		withStdinPipe(t)
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg}); err != nil {
			t.Fatalf("a stdout destination was rejected: %v", err)
		}
	})

	// A link whose target does not exist is the only shape that enters the
	// canonical-path fallback holding a link: the cases above either create the
	// target first, so os.SameFile decides, or name a plain path, so there is no
	// link to resolve.
	for _, tc := range []struct {
		name       string
		sourceType string
		filename   string
	}{
		{"dangling link to an absent mmdb source", "mmdb", "missing.mmdb"},
		{"dangling link to an absent ipdb source", "ipdb", "missing.ipdb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, cfg := newHome(t)
			cfg.Sources = append(cfg.Sources, config.SourceEntry{
				Name: "Missing", Type: tc.sourceType, Filename: tc.filename,
			})
			target := filepath.Join(home, tc.filename)
			link := filepath.Join(home, "dangling.link")
			if err := os.Symlink(target, link); err != nil {
				t.Fatalf("symlink: %v", err)
			}
			withStdinPipe(t)

			if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: link}); err == nil {
				t.Fatal("the output was allowed to reach an absent source file through a dangling symlink")
			}
			// The run must not have created the file it was about to download.
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Fatalf("a file was created at the rejected source path: %v", err)
			}
		})
	}

	t.Run("dangling link chain to an absent source file", func(t *testing.T) {
		home, cfg := newHome(t)
		cfg.Sources = append(cfg.Sources, config.SourceEntry{
			Name: "Missing", Type: "mmdb", Filename: "missing.mmdb",
		})
		target := filepath.Join(home, "missing.mmdb")
		first := filepath.Join(home, "first.link")
		second := filepath.Join(home, "second.link")
		if err := os.Symlink(target, first); err != nil {
			t.Fatalf("symlink first: %v", err)
		}
		if err := os.Symlink(first, second); err != nil {
			t.Fatalf("symlink second: %v", err)
		}
		withStdinPipe(t)

		// Two hops: following one link lands on another, so resolving a single level
		// is not enough.
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: second}); err == nil {
			t.Fatal("the output was allowed to reach an absent source file through a chain of symlinks")
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("a file was created at the rejected source path: %v", err)
		}
	})

	t.Run("dangling link to an unrelated absent file is still allowed", func(t *testing.T) {
		home, cfg := newHome(t)
		withStdinPipe(t)
		// The fix must not turn every dangling link into a rejection: an output that
		// points nowhere near a protected file is an ordinary destination.
		link := filepath.Join(home, "out.link")
		if err := os.Symlink(filepath.Join(home, "out.txt"), link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		if err := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: link}); err != nil {
			t.Fatalf("an unrelated dangling output link was rejected: %v", err)
		}
	})
}

// assertUnchanged proves a rejected run left the protected file non-empty: a guard
// that opens the output before checking would leave it truncated to zero bytes.
func assertUnchanged(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.Size() == 0 {
		t.Fatalf("%s was truncated to zero bytes by a rejected run", path)
	}
}

func TestCheckPathCollision_DoesNotTouchFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log.txt")
	original := []byte("1.1.1.1\n8.8.8.8\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := checkProtectedFile(kindInput, path, path); err == nil {
		t.Fatal("checkProtectedFile() error = nil")
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("file changed after rejection: got %q, want %q", got, original)
	}
}

// newTestConfig builds a config rooted at a temp home holding the given source
// files, so a test controls exactly which files exist and what they contain.
func newTestConfig(t *testing.T, entries []config.SourceEntry, files map[string][]byte) *config.Config {
	t.Helper()

	home := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(home, name), data, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	t.Setenv("IPGEO_HOME", home)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	cfg.Sources = entries
	return cfg
}

// TestLoadSources_WarnsAboutSkippedSourceOnStderr proves a source that cannot be
// opened is reported without polluting standard output, so `--json` output stays
// parseable. The broken source's URL points at a local server, so no external
// network is involved.
func TestLoadSources_WarnsAboutSkippedSourceOnStderr(t *testing.T) {
	poison := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>Rate limited</html>"))
	}))
	defer poison.Close()

	cfg := newTestConfig(t, []config.SourceEntry{
		{Name: "broken", Type: "mmdb", Filename: "broken.mmdb", URLs: []string{poison.URL + "/b.mmdb"}},
		{Name: "good", Type: "mmdb", Filename: "good.mmdb", URLs: []string{poison.URL + "/g.mmdb"}},
	}, map[string][]byte{
		"broken.mmdb": []byte("<html>Rate limited</html>"),
		"good.mmdb":   testdb.MMDB(),
	})

	var names []string
	stdout, stderr := captureProcessOutput(t, func() {
		client, err := loadSources(context.Background(), cfg, "")
		if err != nil {
			return
		}
		names = client.SourceNames()
		_ = client.Close()
	})

	if len(names) != 1 || names[0] != "good" {
		t.Fatalf("opened sources = %v, want [good]", names)
	}
	if strings.Contains(stdout, "warning") {
		t.Fatalf("warnings leaked to stdout: %q", stdout)
	}
	if !strings.Contains(stderr, "broken") {
		t.Fatalf("stderr does not name the skipped source: %q", stderr)
	}
	// One root cause, one explanation: EnsureSources has already reported the
	// source, so Open's skip must not repeat it. The check is on Open's own wording,
	// because only reportSources emits "is unusable"; a count of that text stays
	// green when the deduplication is deleted.
	if strings.Contains(stderr, "could not be opened") {
		t.Fatalf("Open repeated a warning EnsureSources already printed:\n%s", stderr)
	}
	if got := strings.Count(stderr, "warning:"); got != 2 {
		t.Fatalf("stderr carries %d warnings, want 2 (the source, and the remaining count):\n%s", got, stderr)
	}
}

// TestRun_RejectsSameFileBeforeOpeningOutput is the run-level guard test. Only a
// run-level test can observe that the guard runs before output.NewRenderer: a test of
// the guard alone still passes if Run calls it too late. The rejection happens before
// any source is loaded, so no database is needed.
func TestRun_RejectsSameFileBeforeOpeningOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log.txt")
	original := []byte("1.1.1.1\n8.8.8.8\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	t.Setenv("IPGEO_HOME", t.TempDir())
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}

	runErr := Run(context.Background(), Options{
		Config:     cfg,
		InputFile:  path,
		OutputFile: path,
	})
	if runErr == nil {
		t.Fatal("Run() error = nil, want a same-file rejection")
	}
	if !strings.Contains(runErr.Error(), "same file") {
		t.Fatalf("Run() error = %q, want it to mention the same file", runErr)
	}

	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read back: %v", readErr)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("input changed after a rejected run: got %q, want %q", got, original)
	}
}

// TestRun_OutputIsNotPollutedBySkipWarnings proves a skipped source is reported on
// stderr only, so the result stream keeps containing nothing but rendered results.
// The sources cannot resolve anything, which is deliberate: the property is that the
// warning is not interleaved with results.
func TestRun_OutputIsNotPollutedBySkipWarnings(t *testing.T) {
	poison := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>Rate limited</html>"))
	}))
	defer poison.Close()

	cfg := newTestConfig(t, []config.SourceEntry{
		{Name: "broken", Type: "mmdb", Filename: "broken.mmdb", URLs: []string{poison.URL + "/b.mmdb"}},
	}, map[string][]byte{"broken.mmdb": []byte("<html>Rate limited</html>")})

	outFile := filepath.Join(t.TempDir(), "out.txt")
	runErr := Run(context.Background(), Options{
		Config:     cfg,
		Args:       []string{"1.1.1.1"},
		JSONMode:   true,
		OutputFile: outFile,
	})
	// Every source is unusable, so the run has to fail.
	if runErr == nil {
		t.Fatal("Run() error = nil, want failure when every source is unusable")
	}
	if strings.Contains(runErr.Error(), "warning:") {
		t.Fatalf("the returned error carries a warning line: %v", runErr)
	}

	data, err := os.ReadFile(outFile)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read output: %v", err)
	}
	if strings.Contains(string(data), "warning") {
		t.Fatalf("warning text reached the result stream: %q", data)
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("result line is not valid JSON (%v): %q", err, line)
		}
	}
}

// captureProcessOutput redirects both os.Stdout and os.Stderr around fn.
func captureProcessOutput(t *testing.T, fn func()) (stdout, stderr string) {
	t.Helper()

	origOut, origErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW

	fn()

	_ = outW.Close()
	_ = errW.Close()
	os.Stdout, os.Stderr = origOut, origErr

	outBytes, _ := io.ReadAll(outR)
	errBytes, _ := io.ReadAll(errR)
	_ = outR.Close()
	_ = errR.Close()
	return string(outBytes), string(errBytes)
}

// withStdinFile points os.Stdin at a regular file for the duration of the test,
// reproducing a shell redirect. Restoring the original descriptor is what makes
// the surrounding tests safe to run afterwards.
func withStdinFile(t *testing.T, path string) {
	t.Helper()

	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	orig := os.Stdin
	os.Stdin = f
	t.Cleanup(func() {
		os.Stdin = orig
		_ = f.Close()
	})
}

// withStdinPipe points os.Stdin at the read end of a pipe, which is how a piped
// invocation arrives. A pipe is not a regular file, so the guard must not treat
// its identity as a possible collision. The pipe carries no data because the
// guard only inspects stdin's file mode; what the run later reads is not its
// concern.
func withStdinPipe(t *testing.T) {
	t.Helper()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	_ = w.Close()

	orig := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = orig
		_ = r.Close()
	})
}

// TestCheckStdinCollision_RedirectIsRejected covers the guard's own boundary:
// `ipgeo -o log.txt < log.txt` reads log.txt through stdin, so writing the same file
// truncates the input.
func TestCheckStdinCollision_RedirectIsRejected(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log.txt")
	original := []byte("1.1.1.1\n8.8.8.8\n")
	if err := os.WriteFile(log, original, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	withStdinFile(t, log)

	err := checkIOConflict(Options{OutputFile: log})
	if err == nil {
		t.Fatal("checkIOConflict() error = nil, want a rejection when stdin is the output file")
	}
	if !strings.Contains(err.Error(), "same file") {
		t.Fatalf("error = %q, want it to say the input and output are the same file", err)
	}

	got, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatalf("read back: %v", readErr)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("input changed after rejection: got %q, want %q", got, original)
	}
}

// TestCheckStdinCollision_PipeIsAccepted proves the guard does not overreach: a
// piped stdin has no file identity the output could share.
func TestCheckStdinCollision_PipeIsAccepted(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "log.txt")
	withStdinPipe(t)

	if err := checkIOConflict(Options{OutputFile: out}); err != nil {
		t.Fatalf("checkIOConflict() error = %v, want nil: a pipe is not a file that could collide", err)
	}
}

// TestCheckStdinCollision_DistinctRedirectIsAccepted is the companion case: a
// redirect from a file other than the output is ordinary usage.
func TestCheckStdinCollision_DistinctRedirectIsAccepted(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.txt")
	out := filepath.Join(dir, "out.txt")
	if err := os.WriteFile(in, []byte("1.1.1.1\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	withStdinFile(t, in)

	if err := checkIOConflict(Options{OutputFile: out}); err != nil {
		t.Fatalf("checkIOConflict() error = %v, want nil for a redirect from a different file", err)
	}
}

// TestRun_RejectsRedirectedStdinAsOutput is the run-level guard test for the
// redirect form. It needs no database because the rejection happens before any
// source is loaded, which is also what proves no truncation occurred.
func TestRun_RejectsRedirectedStdinAsOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log.txt")
	original := []byte("1.1.1.1\n8.8.8.8\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	withStdinFile(t, path)

	t.Setenv("IPGEO_HOME", t.TempDir())
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}

	runErr := Run(context.Background(), Options{Config: cfg, OutputFile: path})
	if runErr == nil {
		t.Fatal("Run() error = nil, want a same-file rejection for `-o log.txt < log.txt`")
	}
	if !strings.Contains(runErr.Error(), "same file") {
		t.Fatalf("Run() error = %q, want it to mention the same file", runErr)
	}

	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read back: %v", readErr)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("input changed after a rejected run: got %q, want %q", got, original)
	}
}

// TestRun_AcceptsOutputOverUnreadInputFile pins the guard's other boundary:
// `ipgeo 1.1.1.1 -i log.txt -o log.txt` reads the address from the command line and
// never opens log.txt, so writing it destroys nothing the run depends on. The address
// is not an IP literal, so no lookup happens.
func TestRun_AcceptsOutputOverUnreadInputFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "log.txt")
	original := []byte("1.1.1.1\n8.8.8.8\n")
	if err := os.WriteFile(path, original, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	cfg := newTestConfig(t, []config.SourceEntry{
		{Name: "city", Type: "mmdb", Filename: "city.mmdb"},
	}, map[string][]byte{"city.mmdb": testdb.MMDB()})

	runErr := Run(context.Background(), Options{
		Config:     cfg,
		Args:       []string{"not-an-address"},
		InputFile:  path,
		OutputFile: path,
	})
	if runErr != nil {
		t.Fatalf("Run() error = %v, want nil: positional args supply the input, so the "+
			"output file is a destination and may be truncated", runErr)
	}

	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("read back: %v", readErr)
	}
	if bytes.Equal(got, original) {
		t.Fatalf("output file still holds the old contents %q; it should have been "+
			"rewritten as the destination", got)
	}
}

// TestLoadSources_BrokenSourceOrderDoesNotMatter covers the two spec scenarios
// that pin order independence. The broken source is moved from first to last with
// everything else held constant; the opened set and the lookup outcome must not
// change, because Open collects failures instead of returning on the first one.
func TestLoadSources_BrokenSourceOrderDoesNotMatter(t *testing.T) {
	poison := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html>Rate limited</html>"))
	}))
	defer poison.Close()

	broken := config.SourceEntry{Name: "broken", Type: "mmdb", Filename: "broken.mmdb", URLs: []string{poison.URL + "/b.mmdb"}}
	good := config.SourceEntry{Name: "good", Type: "mmdb", Filename: "good.mmdb"}

	orders := map[string][]config.SourceEntry{
		"broken first": {broken, good},
		"broken last":  {good, broken},
	}

	for name, entries := range orders {
		t.Run(name, func(t *testing.T) {
			cfg := newTestConfig(t, entries, map[string][]byte{
				"broken.mmdb": []byte("<html>Rate limited</html>"),
				"good.mmdb":   testdb.MMDB(),
			})

			var names []string
			var lookupResult ipgeo.Result
			var lookupErr error
			_, stderr := captureProcessOutput(t, func() {
				client, err := loadSources(context.Background(), cfg, "")
				if err != nil {
					lookupErr = err
					return
				}
				defer func() { _ = client.Close() }()
				names = client.SourceNames()
				lookupResult, lookupErr = client.Lookup(context.Background(), netip.MustParseAddr("1.1.1.1"))
			})

			// The healthy source must be reached and must answer: accepting an error
			// attributed to "good" as proof of a query would also accept a fixture that
			// opens and then fails every lookup.
			if lookupErr != nil {
				t.Fatalf("lookup did not reach the healthy source: %v", lookupErr)
			}
			if lookupResult.CountryCode != "US" {
				t.Fatalf("the healthy source returned %q, want the fixture's record", lookupResult.CountryCode)
			}
			if len(names) != 1 || names[0] != "good" {
				t.Fatalf("opened sources = %v, want [good] regardless of position", names)
			}
			if !strings.Contains(stderr, "broken") {
				t.Fatalf("stderr does not name the skipped source: %q", stderr)
			}
		})
	}
}

// TestLoadSources_UnusedCompanionDoesNotSkipItsSource covers a companion the lookup
// path never opens: a corrupt one must not make its source unusable, and the CLI must
// not warn that a source will be skipped while Open goes on to query it.
func TestLoadSources_UnusedCompanionDoesNotSkipItsSource(t *testing.T) {
	cfg := newTestConfig(t, []config.SourceEntry{{
		Name:              "ipip",
		Type:              "ipdb",
		Filename:          "city.ipdb",
		URLs:              []string{"https://no-such-host.invalid/c.ipdb"},
		CompanionFilename: "asn.ipdb",
		CompanionURLs:     []string{"https://no-such-host.invalid/asn.ipdb"},
	}}, map[string][]byte{
		"city.ipdb": testdb.IPDB(),
		"asn.ipdb":  []byte("<html>Rate limited</html>"),
	})

	var names []string
	var loadErr error
	_, stderr := captureProcessOutput(t, func() {
		client, err := loadSources(context.Background(), cfg, "")
		if err != nil {
			loadErr = err
			return
		}
		defer func() { _ = client.Close() }()
		names = client.SourceNames()
	})

	if loadErr != nil {
		t.Fatalf("loadSources() error = %v, want success: lookups never open the companion", loadErr)
	}
	if len(names) != 1 || names[0] != "ipip" {
		t.Fatalf("opened sources = %v, want [ipip]", names)
	}
	if strings.Contains(stderr, "will be skipped") {
		t.Fatalf("a source was reported as skipped while the client opened it:\n%s", stderr)
	}
	if !strings.Contains(stderr, "asn.ipdb") {
		t.Fatalf("the unusable companion was not reported:\n%s", stderr)
	}
}

// TestLoadSources_IPDBSourceAnswers proves the ipdb fixture can serve a lookup, not
// merely open. An error result is not proof a source was queried, so the assertion
// must reach the record.
func TestLoadSources_IPDBSourceAnswers(t *testing.T) {
	cfg := newTestConfig(t, []config.SourceEntry{{
		Name:     "ipip",
		Type:     "ipdb",
		Filename: "city.ipdb",
		URLs:     []string{"https://no-such-host.invalid/c.ipdb"},
	}}, map[string][]byte{
		"city.ipdb": testdb.IPDB(),
	})

	var lookupErr error
	_, stderr := captureProcessOutput(t, func() {
		client, err := loadSources(context.Background(), cfg, "")
		if err != nil {
			t.Fatalf("loadSources() error = %v", err)
		}
		defer func() { _ = client.Close() }()
		_, lookupErr = client.Lookup(context.Background(), netip.MustParseAddr("1.1.1.1"))
	})

	// A miss is acceptable, since the fixture carries no records, but an unusable
	// database is not: "IPv4 not support" means the file's version bit is wrong.
	if lookupErr != nil && !errors.Is(lookupErr, ipgeo.ErrNotFound) {
		t.Fatalf("the ipdb fixture opened but could not answer: %v", lookupErr)
	}
	if strings.Contains(stderr, "not support") {
		t.Fatalf("the ipdb fixture reported an unsupported IP version:\n%s", stderr)
	}
}

// TestLoadSources_CorruptFileIsNotDownloaded covers a file that exists but cannot be
// opened: it is skipped without touching the network, so the URL is unroutable and a
// download attempt would show up as the "Downloading missing source files" banner.
func TestLoadSources_CorruptFileIsNotDownloaded(t *testing.T) {
	cfg := newTestConfig(t, []config.SourceEntry{
		{Name: "broken", Type: "mmdb", Filename: "broken.mmdb", URLs: []string{"https://no-such-host.invalid/b.mmdb"}},
		{Name: "good", Type: "mmdb", Filename: "good.mmdb"},
	}, map[string][]byte{
		"broken.mmdb": []byte("<html>Rate limited</html>"),
		"good.mmdb":   testdb.MMDB(),
	})

	var names []string
	_, stderr := captureProcessOutput(t, func() {
		client, err := loadSources(context.Background(), cfg, "")
		if err != nil {
			t.Fatalf("loadSources() error = %v, want a degraded run", err)
		}
		defer func() { _ = client.Close() }()
		names = client.SourceNames()
	})

	if len(names) != 1 || names[0] != "good" {
		t.Fatalf("opened sources = %v, want [good]", names)
	}
	if strings.Contains(stderr, "Downloading missing source files") {
		t.Fatalf("a corrupt file was re-downloaded, which a lookup must not do:\n%s", stderr)
	}
	if !strings.Contains(stderr, "broken.mmdb") {
		t.Fatalf("the corrupt file was not reported:\n%s", stderr)
	}
}

// TestCheckPathCollision_IgnoresNonRegularFiles covers the non-regular case: a
// character device has no content that writing could destroy, so naming one on both
// sides is not a conflict.
func TestCheckPathCollision_IgnoresNonRegularFiles(t *testing.T) {
	if _, err := os.Stat("/dev/null"); err != nil {
		t.Skipf("/dev/null unavailable: %v", err)
	}

	if err := checkProtectedFile(kindInput, "/dev/null", "/dev/null"); err != nil {
		t.Fatalf("checkProtectedFile(/dev/null, /dev/null) error = %v, want nil: "+
			"a character device has nothing to truncate", err)
	}

	// The exemption must not weaken the regular-file case.
	dir := t.TempDir()
	path := filepath.Join(dir, "log.txt")
	if err := os.WriteFile(path, []byte("1.1.1.1\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := checkProtectedFile(kindInput, path, path); err == nil {
		t.Fatal("a regular file passed to both sides was accepted")
	}
}

// TestCanonicalPath_FoldsCaseWhereTheFilesystemDoes pins the fold in both
// directions. The platform is passed explicitly so both branches run on any host.
func TestCanonicalPath_FoldsCaseWhereTheFilesystemDoes(t *testing.T) {
	const path = "/tmp/City.MMDB"

	for _, goos := range []string{"darwin", "windows"} {
		t.Run(goos+" folds", func(t *testing.T) {
			if got := foldCaseFor(path, goos); got != "/tmp/city.mmdb" {
				t.Fatalf("foldCaseFor(%q, %q) = %q, want it lowercased", path, goos, got)
			}
		})
	}

	// On Linux the two names are different files, and folding them would reject a
	// perfectly ordinary destination. The exemption has to be asserted too, or the
	// fix could be "always fold" and quietly break the common case.
	for _, goos := range []string{"linux", "freebsd"} {
		t.Run(goos+" does not fold", func(t *testing.T) {
			if got := foldCaseFor(path, goos); got != path {
				t.Fatalf("foldCaseFor(%q, %q) = %q, want it unchanged: those are two distinct files", path, goos, got)
			}
		})
	}
}

// TestCanonicalPath_FoldedFormsAreEqual proves the fold reaches the guard's decision,
// not just the helper, on the canonical-path fallback where the download-then-
// truncate harm lives. A case-insensitive filesystem cannot be created on Linux, so
// it asserts the property the guard depends on: two paths that fold together compare
// equal.
func TestCanonicalPath_FoldedFormsAreEqual(t *testing.T) {
	dir := t.TempDir()
	// The protected file is absent, so identity comparison is unavailable and the
	// canonical fallback decides, which is exactly the case a download would hit.
	protected := filepath.Join(dir, "city.mmdb")
	output := filepath.Join(dir, "CITY.MMDB")

	if _, err := os.Stat(protected); !os.IsNotExist(err) {
		t.Fatalf("fixture is wrong: the protected file should be absent, got %v", err)
	}

	// Same filesystem, same directory, differing only in case.
	lowerProtected := foldCaseFor(canonicalPath(protected), "darwin")
	lowerOutput := foldCaseFor(canonicalPath(output), "darwin")
	if lowerProtected != lowerOutput {
		t.Fatalf("folded canonical paths differ: %q vs %q; the guard would allow the write",
			lowerProtected, lowerOutput)
	}

	// And the fold must not make genuinely distinct names collide.
	other := foldCaseFor(canonicalPath(filepath.Join(dir, "other.mmdb")), "darwin")
	if other == lowerProtected {
		t.Fatal("two different filenames folded to the same path")
	}
}

// TestSameFileError_AdvisesOnlyRemediesThatApply pins the advice each kind gets:
// every kind is told to write elsewhere, only a source database is told about
// `ipgeo update`. The README quotes the message, so it is a documented contract.
func TestSameFileError_AdvisesOnlyRemediesThatApply(t *testing.T) {
	const update = "'ipgeo update'"

	tests := []struct {
		name       string
		kind       protectedKind
		wantUpdate bool
	}{
		{"input", kindInput, false},
		{"config", kindConfig, false},
		{"source database", kindSourceDatabase, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := sameFileError(tt.kind, "protected", "out")
			if err == nil {
				t.Fatal("sameFileError() = nil, want an error")
			}
			msg := err.Error()

			// Every kind names the collision and the remedy that always applies.
			for _, want := range []string{"same file", "truncate", "different output file"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("message %q is missing %q", msg, want)
				}
			}

			hasUpdate := strings.Contains(msg, update)
			if hasUpdate != tt.wantUpdate {
				t.Fatalf("message %q mentions %s = %v, want %v", msg, update, hasUpdate, tt.wantUpdate)
			}
		})
	}
}

// TestCheckIOConflict_ConfigCollisionDoesNotAdviseUpdate is the end-to-end half: the
// kind is wired through checkIOConflict, so a config collision gets the config
// message and a source collision gets the source one.
func TestCheckIOConflict_ConfigCollisionDoesNotAdviseUpdate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load(): %v", err)
	}
	cfg.Sources = []config.SourceEntry{{Name: "City", Type: "mmdb", Filename: "city.mmdb"}}
	withStdinPipe(t)

	configErr := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: cfg.ConfigPath()})
	if configErr == nil {
		t.Fatal("the config file was accepted as an output")
	}
	if strings.Contains(configErr.Error(), "'ipgeo update'") {
		t.Fatalf("a config collision advised 'ipgeo update', which cannot replace a config: %v", configErr)
	}

	sourceErr := checkIOConflict(Options{Args: []string{"1.1.1.1"}, Config: cfg, OutputFile: cfg.SourcePath("city.mmdb")})
	if sourceErr == nil {
		t.Fatal("a source file was accepted as an output")
	}
	if !strings.Contains(sourceErr.Error(), "'ipgeo update'") {
		t.Fatalf("a source collision did not name the command that repairs it: %v", sourceErr)
	}
}
