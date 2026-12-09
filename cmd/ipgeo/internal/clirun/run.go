// Package clirun wires CLI options to the ipgeo client and the input/output streams.
package clirun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/kibaamor/ipstream"

	"github.com/kibaamor/ipgeo"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/config"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/input"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/output"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/sources"
	"github.com/kibaamor/ipgeo/cmd/ipgeo/internal/updater"
)

const streamBufferSize = 32 * 1024

// Options are the inputs Run needs: the loaded config, positional arguments,
// and the JSON/source/input/output flag values.
type Options struct {
	Config     *config.Config
	Args       []string
	JSONMode   bool
	SourceName string
	InputFile  string
	OutputFile string
}

// Run resolves the selected sources, opens them, and streams input through the
// configured renderer until the input ends; ctx cancellation is honored by source
// downloads and lookups but not by a blocked input read.
func Run(ctx context.Context, opts Options) (runErr error) {
	if err := checkIOConflict(opts); err != nil {
		return err
	}

	svc, err := loadSources(ctx, opts.Config, opts.SourceName)
	if err != nil {
		return err
	}
	defer func() {
		runErr = errors.Join(runErr, svc.Close())
	}()

	in, err := input.NewReader(opts.Args, opts.InputFile)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	renderer, closer, err := output.NewRenderer(opts.OutputFile, opts.JSONMode)
	if err != nil {
		return err
	}

	err = streamInput(ctx, in, renderer, svc.Lookup)
	return errors.Join(err, closer.Close())
}

func streamInput(ctx context.Context, in io.Reader, renderer output.Renderer, lookup func(context.Context, netip.Addr) (ipgeo.Result, error)) (runErr error) {
	var streamErr error
	streamer := ipstream.NewStreamer(ipstream.HandleFunc(func(raw []byte, addr netip.Addr) {
		if streamErr != nil {
			return
		}
		streamErr = handleSegment(ctx, renderer, lookup, raw, addr)
	}))
	defer func() {
		runErr = errors.Join(runErr, renderer.Flush())
	}()

	buf := make([]byte, streamBufferSize)
	for {
		n, readErr := in.Read(buf)
		if n > 0 {
			streamer.Write(buf[:n])
			if streamErr != nil {
				return streamErr
			}
			if err := renderer.Flush(); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			streamer.Flush()
			if streamErr != nil {
				return streamErr
			}
			return nil
		}
		if readErr != nil {
			streamer.Flush()
			return errors.Join(readErr, streamErr)
		}
	}
}

func handleSegment(ctx context.Context, renderer output.Renderer, lookup func(context.Context, netip.Addr) (ipgeo.Result, error), raw []byte, addr netip.Addr) error {
	if err := renderer.WriteRaw(raw); err != nil {
		return err
	}
	if !addr.IsValid() {
		return nil
	}
	result, err := lookup(ctx, addr.WithZone(""))
	if err != nil {
		if errors.Is(err, ipgeo.ErrNotFound) {
			return nil
		}
		return err
	}
	return renderer.WriteResult(result)
}

// checkIOConflict rejects a run whose output is a file the run reads or manages. The
// output is opened with os.Create, which truncates immediately, so a collision destroys
// the file before the run has finished with it.
//
// The protected set is the input the run will actually read, every configured source
// file whether or not --source selects it, and the config file. --source chooses what
// to query, not what may be destroyed.
func checkIOConflict(opts Options) error {
	if opts.OutputFile == "" {
		return nil // stdout destination: nothing to truncate
	}

	// The input is resolved first: it is the one protected path that may be stdin.
	if len(opts.Args) == 0 {
		if opts.InputFile != "" {
			if err := checkProtectedFile(kindInput, opts.InputFile, opts.OutputFile); err != nil {
				return err
			}
		} else if err := checkStdinCollision(opts.OutputFile); err != nil {
			return err
		}
	}

	for _, p := range protectedSourcePaths(opts.Config) {
		if err := checkProtectedFile(p.kind, p.path, opts.OutputFile); err != nil {
			return err
		}
	}
	return nil
}

// protectedPath is a path the guard protects, with the kind that decides the
// rejection's advice. The kind travels with the path because deriving it from the
// spelling would break when a source file is legitimately named config.yaml.
type protectedPath struct {
	kind protectedKind
	path string
}

// protectedSourcePaths lists the files the run manages besides its input.
// Companions are included even for types whose reader never opens them: the guard
// answers "may this run destroy this file".
func protectedSourcePaths(cfg *config.Config) []protectedPath {
	if cfg == nil {
		return nil
	}
	paths := make([]protectedPath, 0, 2*len(cfg.Sources)+1)
	for _, source := range cfg.Sources {
		paths = append(paths, protectedPath{kindSourceDatabase, cfg.SourcePath(source.Filename)})
		if source.CompanionFilename != "" {
			paths = append(paths, protectedPath{kindSourceDatabase, cfg.SourcePath(source.CompanionFilename)})
		}
	}
	return append(paths, protectedPath{kindConfig, cfg.ConfigPath()})
}

// checkProtectedFile rejects an output that resolves to a protected file. It
// compares identities when both paths exist, which catches the aliases a string
// comparison cannot (symlink, hard link, "./" prefix, symlinked parent). When the
// protected file is absent there is no inode to compare, so it falls back to
// canonical paths: that is the case where `-o <absent source>` would download the
// database and truncate it in one invocation. Only regular files participate, so
// `-i /dev/null -o /dev/null` is not a conflict.
func checkProtectedFile(kind protectedKind, protectedPath, outputPath string) error {
	protectedInfo, err := os.Stat(protectedPath)
	if err == nil && !protectedInfo.Mode().IsRegular() {
		return nil
	}

	outputInfo, outputErr := os.Stat(outputPath)
	if err == nil && outputErr == nil {
		if !os.SameFile(protectedInfo, outputInfo) {
			return nil
		}
		return sameFileError(kind, protectedPath, outputPath)
	}

	// At least one side is absent, so identity is unavailable. Two paths that
	// resolve to the same place still collide.
	if canonicalPath(protectedPath) != canonicalPath(outputPath) {
		return nil
	}
	return sameFileError(kind, protectedPath, outputPath)
}

// canonicalPath resolves a path to its absolute, symlink-free form so two spellings
// of one location compare equal. A leaf that does not exist is followed through its
// link chain by hand, then the parent of wherever the chain ends is resolved. The
// result is case-folded where the filesystem compares names case-insensitively, the
// same fold config.sourceFilenameConflictKey applies.
func canonicalPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return foldCase(filepath.Clean(path))
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return foldCase(resolved)
	}
	// The leaf, or something in its chain, does not exist. EvalSymlinks refuses to
	// walk a dangling link, and that is exactly the absent-source collision this
	// guard exists to catch, so the chain is followed by hand.
	leaf, ok := resolveDanglingLeaf(abs)
	if !ok {
		return foldCase(abs)
	}
	dir, base := filepath.Split(leaf)
	if resolved, err := filepath.EvalSymlinks(filepath.Clean(dir)); err == nil {
		return foldCase(filepath.Join(resolved, base))
	}
	return foldCase(leaf)
}

// foldCase lowercases a canonical path where the filesystem compares names
// case-insensitively, matching config.sourceFilenameConflictKey. Folding on Linux
// would report a collision between two genuinely distinct files.
func foldCase(path string) string {
	return foldCaseFor(path, runtime.GOOS)
}

// foldCaseFor is foldCase with the platform named explicitly, so both branches are
// testable on a host with one filesystem.
func foldCaseFor(path, goos string) string {
	if goos == "windows" || goos == "darwin" {
		return strings.ToLower(path)
	}
	return path
}

// resolveDanglingLeaf follows a path's final-component link chain past links whose
// targets do not exist, and returns the path the chain ends at. Only the leaf is
// followed: a missing parent means the output cannot be created there either, so
// there is no collision to report.
func resolveDanglingLeaf(path string) (string, bool) {
	const maxLinks = 255 // Linux's ELOOP limit; a bound keeps a link cycle finite.
	for range maxLinks {
		info, err := os.Lstat(path)
		if err != nil {
			// Nothing at this path: if it is the tail of a link chain, the chain has
			// led to a name that does not exist, which is the answer.
			return path, true
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return path, true
		}
		target, err := os.Readlink(path)
		if err != nil {
			return path, true
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = filepath.Clean(target)
	}
	return path, false
}

// checkStdinCollision is the guard for the form with neither positional arguments
// nor --input, where the run reads standard input. Only a regular file
// participates: a pipe, a terminal, or /dev/null has no identity the output could
// share, and refusing those would break ordinary piping.
func checkStdinCollision(outputPath string) error {
	inputInfo, err := os.Stdin.Stat()
	if err != nil {
		// Without an identity for stdin there is no collision to report.
		return nil //nolint:nilerr // the reader reports its own stdin errors
	}
	if !inputInfo.Mode().IsRegular() {
		return nil
	}

	outputInfo, err := os.Stat(outputPath)
	if err != nil {
		// A missing output cannot alias stdin, and stdin is not a path the run would
		// create: there is nothing to download or overwrite.
		return nil //nolint:nilerr // no output identity means no collision to report
	}
	if !os.SameFile(inputInfo, outputInfo) {
		return nil
	}
	return sameFileError(kindInput, "standard input", outputPath)
}

// protectedKind says what a protected path is, so the rejection can name a remedy
// that applies to it: `ipgeo update` replaces source files and nothing else.
type protectedKind int

const (
	// kindInput is the file the run reads, or standard input.
	kindInput protectedKind = iota
	// kindSourceDatabase is a configured source file, primary or companion.
	kindSourceDatabase
	// kindConfig is the configuration file the run loaded.
	kindConfig
)

// sameFileError names the conflict and what to do instead. Every kind is told to
// write somewhere else, because that always works; only a source database is told
// about `ipgeo update`.
func sameFileError(kind protectedKind, protectedPath, outputPath string) error {
	const differentOutput = "choose a different output file"
	if kind != kindSourceDatabase {
		return fmt.Errorf("%s and output %s are the same file: writing would truncate it; %s", protectedPath, outputPath, differentOutput)
	}
	return fmt.Errorf("%s and output %s are the same file: writing would truncate it; %s, or run 'ipgeo update' to replace it", protectedPath, outputPath, differentOutput)
}

func loadSources(ctx context.Context, cfg *config.Config, sourceName string) (*ipgeo.Client, error) {
	selected, err := sources.Select(cfg.Sources, sourceName)
	if err != nil {
		return nil, err
	}
	// reported names the sources EnsureSources has already explained. Open will
	// skip the same ones, and repeating the warning here would say the same thing
	// twice: silent degradation is the risk, not insufficient repetition.
	reported, err := updater.EnsureSources(ctx, cfg, selected)
	if err != nil {
		return nil, err
	}

	creators, err := sources.Creators(selected, cfg.SourcePath)
	if err != nil {
		return nil, err
	}
	client, err := ipgeo.Open(creators...)
	if err != nil {
		return nil, err
	}
	// A skipped source narrows the fallback chain instead of failing the run, but
	// the user must be told: silently serving results from fewer sources would
	// look like a result quality problem rather than a broken database.
	for _, skipped := range client.SkippedSources() {
		if slices.Contains(reported, skipped.Name) {
			continue
		}
		fmt.Fprintf(os.Stderr, "warning: source %s could not be opened and will be skipped: %v\n", skipped.Name, skipped.Err)
	}
	return client, nil
}
