package cmd

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/config"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/testdb"
)

func TestRootCmd_UpdateCommand(t *testing.T) {
	root := buildRootCmd(context.Background(), &config.Config{})

	updateCmd, _, err := root.Find([]string{"update"})
	if err != nil {
		t.Fatalf("Find(update) error: %v", err)
	}
	if updateCmd == nil || updateCmd.Use != "update" {
		t.Fatalf("Find(update) = %v, want update command", updateCmd)
	}
	if updateCmd.Short != "Update source database files" {
		t.Fatalf("update Short = %q, want \"Update source database files\"", updateCmd.Short)
	}
}

func TestRootCmd_InvalidSourceNameReturnsSourceNameError(t *testing.T) {
	root := buildRootCmd(context.Background(), &config.Config{
		Sources: []config.SourceEntry{
			{
				Name:     "Configured",
				Type:     "mmdb",
				Filename: "configured.mmdb",
				URLs:     []string{"https://example.com/configured.mmdb"},
			},
		},
	})
	root.SetArgs([]string{"--source", "missing", "203.0.113.1"})

	var err error
	out := captureStdout(t, func() {
		err = root.ExecuteContext(context.Background())
	})
	if err == nil {
		t.Fatal("Execute() error = nil")
	}
	wantErr := `source "missing" not found; run 'ipgeo info' to list available sources`
	if err.Error() != wantErr {
		t.Fatalf("Execute() error = %q, want %q", err.Error(), wantErr)
	}
	if out != "" {
		t.Fatalf("stdout = %q, want empty output", out)
	}
}

func TestInfoCmd_PrintsCompanionFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(`
sources:
  - name: Test
    type: xdb
    filename: test.xdb
    urls:
      - https://example.com/test.xdb
    companion_filename: test-v6.xdb
    companion_urls:
      - https://example.com/test-v6.xdb
`), 0o644); err != nil {
		t.Fatal(err)
	}
	// A genuine database of each version, so the usability verdict is reached rather
	// than short-circuited by a malformed file.
	if err := os.WriteFile(filepath.Join(home, "test.xdb"), testdb.XDB(4), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "test-v6.xdb"), testdb.XDB(6), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}

	out := captureStdout(t, func() {
		root := buildRootCmd(context.Background(), cfg)
		root.SetArgs([]string{"info"})
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
	})

	for _, want := range []string{
		"    companion file:   test-v6.xdb\n",
		"    companion path:   " + filepath.Join(home, "test-v6.xdb") + "\n",
		"    usable: yes\n",
		"    companion usable: yes\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("info output missing %q in:\n%s", want, out)
		}
	}
}

// TestInfoCmd_ReportsUsabilityNotExistence pins that `info` reports whether the
// file is usable, the check the run applies once the file is present. A bare stat
// printed a positive finding for a file that was present but unusable, which
// contradicts the run for a user consulting `info` to understand a skip; a missing
// file is reported as missing here, while a run downloads it.
func TestInfoCmd_ReportsUsabilityNotExistence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(`
sources:
  - name: Poisoned
    type: mmdb
    filename: poisoned.mmdb
    urls:
      - https://example.com/poisoned.mmdb
  - name: Absent
    type: mmdb
    filename: absent.mmdb
    urls:
      - https://example.com/absent.mmdb
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "poisoned.mmdb"), []byte("<html>Rate limited</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}

	out := captureStdout(t, func() {
		root := buildRootCmd(context.Background(), cfg)
		root.SetArgs([]string{"info"})
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
	})

	if strings.Contains(out, "usable: yes") {
		t.Fatalf("info reported an unusable file as usable:\n%s", out)
	}
	// The poisoned file and the missing one are distinguished because the remedies
	// differ.
	for _, want := range []string{"usable: no (", "missing"} {
		if !strings.Contains(out, want) {
			t.Fatalf("info output missing %q in:\n%s", want, out)
		}
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	original := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() {
		os.Stdout = original
		_ = r.Close()
	}()

	fn()

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// TestRootCmd_UpdateEndToEnd exercises `ipgeo update` through cobra rather than
// calling UpdateAll directly, because the wiring between the subcommand and the updater
// is otherwise untested. The server serves one valid database and refuses the other, so
// the outcome is a partial refresh.
func TestRootCmd_UpdateEndToEnd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("IPGEO_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(`
sources:
  - name: Good
    type: mmdb
    filename: good.mmdb
    urls:
      - PLACEHOLDER_GOOD
  - name: Broken
    type: mmdb
    filename: broken.mmdb
    urls:
      - PLACEHOLDER_BROKEN
`), 0o644); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/good.mmdb" {
			_, _ = w.Write(testdb.MMDB())
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	raw, err := os.ReadFile(filepath.Join(home, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.ReplaceAll(string(raw), "PLACEHOLDER_GOOD", server.URL+"/good.mmdb")
	updated = strings.ReplaceAll(updated, "PLACEHOLDER_BROKEN", server.URL+"/broken.mmdb")
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}

	var runErr error
	captureStdout(t, func() {
		root := buildRootCmd(context.Background(), cfg)
		root.SetArgs([]string{"update"})
		runErr = root.Execute()
	})

	if runErr == nil {
		t.Fatal("update exited zero although one download failed")
	}
	if !strings.Contains(runErr.Error(), "broken.mmdb") {
		t.Fatalf("update error = %q, want it to name the failed file", runErr)
	}
	// The file that did download must be in place: a failed sibling does not undo it.
	if _, statErr := os.Stat(filepath.Join(home, "good.mmdb")); statErr != nil {
		t.Fatalf("the successfully downloaded file is missing: %v", statErr)
	}
}
