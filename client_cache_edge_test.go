package ipgeo

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestNewCachedSourceRejectsZeroSize(t *testing.T) {
	_, err := newCachedSource(newMockSource("db"), 0, 0, 0)
	if err == nil {
		t.Fatalf("newCachedSource(size=0) error = nil, want error")
	}
	if !strings.Contains(err.Error(), "create cache") {
		t.Fatalf("newCachedSource(size=0) error = %v, want create cache error", err)
	}
}

func TestSingleflightSourceUnexpectedSharedType(t *testing.T) {
	sf := newSingleflightSource(newMockSource("db"))
	addr := netip.MustParseAddr("1.2.3.4")
	inFlight := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan struct{})

	go func() {
		defer close(firstDone)
		_, _, _ = sf.group.Do(addr.String(), func() (any, error) {
			close(inFlight)
			<-release
			return "not a result", nil
		})
	}()
	<-inFlight

	timer := time.AfterFunc(50*time.Millisecond, func() { close(release) })
	_, err := sf.Lookup(context.Background(), addr)
	if !timer.Stop() {
		<-firstDone
	} else {
		close(release)
		<-firstDone
	}
	if err == nil {
		t.Fatal("Lookup() error = nil, want unexpected type error")
	}
	if !strings.Contains(err.Error(), "unexpected type string") {
		t.Fatalf("Lookup() error = %v, want unexpected type string", err)
	}
}

func TestSingleflightSourcePropagatesLookupAndCloseErrors(t *testing.T) {
	lookupErr := errors.New("lookup broken")
	src := newMockSource("db")
	src.addErr(lookupErr)
	sf := newSingleflightSource(src)

	_, err := sf.Lookup(context.Background(), testAddr)
	if !errors.Is(err, lookupErr) {
		t.Fatalf("Lookup() error = %v, want lookupErr", err)
	}
	if err := sf.Close(); err != nil {
		t.Fatalf("Close() error: %v", err)
	}
	if !src.closed {
		t.Fatal("wrapped source was not closed")
	}
}

func TestClientCloseReturnsJoinedErrorsAndClearsSources(t *testing.T) {
	err1 := errors.New("close db1")
	err2 := errors.New("close db2")
	src1 := &closeErrorSource{mockSource: newMockSource("db1"), closeErr: err1}
	src2 := &closeErrorSource{mockSource: newMockSource("db2"), closeErr: err2}
	c, err := Open(Wrap(src1), Wrap(src2))
	if err != nil {
		t.Fatalf("Open() error: %v", err)
	}

	err = c.Close()
	if !errors.Is(err, err1) || !errors.Is(err, err2) {
		t.Fatalf("Close() error = %v, want both close errors", err)
	}
	if c.sources != nil {
		t.Fatalf("sources = %#v, want nil after Close()", c.sources)
	}
	if c.sourceByName != nil {
		t.Fatalf("sourceByName = %#v, want nil after Close()", c.sourceByName)
	}
	if !src1.closed || !src2.closed {
		t.Fatalf("closed flags = %v/%v, want both true", src1.closed, src2.closed)
	}
}

func TestOpenCreatorErrorSkipsFailingSourceAndKeepsOthers(t *testing.T) {
	sentinelErr := errors.New("creator broken")
	src := newMockSource("db")
	failing := SourceCreator{
		name:  "broken",
		build: func() (Source, error) { return nil, sentinelErr },
	}

	c, err := Open(Wrap(src), failing)
	if err != nil {
		t.Fatalf("Open() error = %v, want nil while one source builds", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	if src.closed {
		t.Fatal("source that opened successfully was closed")
	}
	if got := c.SourceNames(); len(got) != 1 || got[0] != "db" {
		t.Fatalf("SourceNames() = %v, want [db]", got)
	}

	skipped := c.SkippedSources()
	if len(skipped) != 1 {
		t.Fatalf("SkippedSources() = %v, want 1 entry", skipped)
	}
	if skipped[0].Name != "broken" {
		t.Fatalf("skipped name = %q, want %q", skipped[0].Name, "broken")
	}
	if !errors.Is(skipped[0].Err, sentinelErr) {
		t.Fatalf("skipped cause = %v, want sentinelErr", skipped[0].Err)
	}
}

func TestOpenAllCreatorsFailReturnsNoUsableSources(t *testing.T) {
	sentinelErr := errors.New("creator broken")
	failing := SourceCreator{
		name:  "broken",
		build: func() (Source, error) { return nil, sentinelErr },
	}

	_, err := Open(failing, failing)
	if !errors.Is(err, ErrNoUsableSources) {
		t.Fatalf("Open() error = %v, want ErrNoUsableSources", err)
	}
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("Open() error = %v, want it to wrap the cause", err)
	}
}

type closeErrorSource struct {
	*mockSource
	closeErr error
}

func (s *closeErrorSource) Close() error {
	s.closed = true
	return s.closeErr
}

// TestOpenAllCreatorsFailDistinguishesUnnamedSources pins the fallback name used when a
// creator built by Wrap fails: naming every such failure "source" would make the error
// unactionable.
func TestOpenAllCreatorsFailDistinguishesUnnamedSources(t *testing.T) {
	first := errors.New("first broken")
	second := errors.New("second broken")

	unnamed := func(err error) SourceCreator {
		return SourceCreator{build: func() (Source, error) { return nil, err }}
	}

	_, err := Open(unnamed(first), unnamed(second))
	if !errors.Is(err, ErrNoUsableSources) {
		t.Fatalf("Open() error = %v, want ErrNoUsableSources", err)
	}
	if !errors.Is(err, first) || !errors.Is(err, second) {
		t.Fatalf("Open() error = %v, want it to join both causes", err)
	}

	for _, want := range []string{"<unnamed source #0>", "<unnamed source #1>"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Open() error = %q, want it to contain %q", err, want)
		}
	}
}

func TestSkippedSources_NilWhenAllSucceed(t *testing.T) {
	c, err := Open(Wrap(newMockSource("db")))
	if err != nil {
		t.Fatalf("Open() error = %v, want nil", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	skipped := c.SkippedSources()
	if skipped != nil {
		t.Fatalf("SkippedSources() = %v, want nil", skipped)
	}
}
