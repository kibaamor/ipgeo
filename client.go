package ipgeo

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync"
)

// Client queries one or more geolocation sources.
//
// A Client is safe for concurrent use by multiple goroutines: Lookup, LookupAll,
// LookupFrom, SourceNames, and SkippedSources may be called concurrently. Close
// is safe to call multiple times and from concurrent goroutines, but it must not
// be called concurrently with SourceNames or a lookup method; the result of doing
// so is undefined, as with io.Closer.
type Client struct {
	sources      []Source
	sourceByName map[string]Source
	skipped      []OpenError
	closeOnce    sync.Once
	closeErr     error
}

// OpenError reports a source creator that failed to build, and the underlying
// cause. Skipped sources do not prevent the client from starting.
type OpenError struct {
	Name string
	Err  error
}

func (e OpenError) Error() string { return fmt.Sprintf("%s: %v", e.Name, e.Err) }

func (e OpenError) Unwrap() error { return e.Err }

// Open creates a new Client from the provided source creators.
// Each creator is built (Create) in order. A creator that fails to build is
// skipped: the client starts with the sources that built, and the failure is
// reported by Client.SkippedSources. When no creator builds, Open returns an error
// naming every failure.
// At least one creator is required (ErrNoSources); source names must be
// unique (ErrDuplicateSource).
func Open(creators ...SourceCreator) (*Client, error) {
	if len(creators) == 0 {
		return nil, ErrNoSources
	}

	sources := make([]Source, 0, len(creators))
	sourceByName := make(map[string]Source, len(creators))
	var skipped []OpenError
	for i, c := range creators {
		src, err := c.Create()
		if err != nil {
			skipped = append(skipped, OpenError{Name: creatorName(c, i), Err: err})
			continue
		}
		name := src.Name()
		if _, exists := sourceByName[name]; exists {
			_ = src.Close()
			closeSources(sources)
			return nil, fmt.Errorf("%w: %q", ErrDuplicateSource, name)
		}
		sources = append(sources, src)
		sourceByName[name] = src
	}

	if len(sources) == 0 {
		errs := make([]error, len(skipped))
		for i, e := range skipped {
			errs[i] = e
		}
		return nil, fmt.Errorf("%w: %w", ErrNoUsableSources, errors.Join(errs...))
	}

	return &Client{sources: sources, sourceByName: sourceByName, skipped: skipped}, nil
}

// creatorName reports the source name a creator would produce. A creator built by
// Wrap carries no name, so the Open index keeps two such failures distinguishable.
func creatorName(c SourceCreator, index int) string {
	if c.name != "" {
		return c.name
	}
	return fmt.Sprintf("<unnamed source #%d>", index)
}

// SkippedSources returns the sources that failed to build, in configuration order.
// The returned slice is a copy, so mutating it does not affect the Client. It
// returns nil when every configured source opened successfully.
func (c *Client) SkippedSources() []OpenError {
	if len(c.skipped) == 0 {
		return nil
	}
	return append([]OpenError(nil), c.skipped...)
}

func closeSources(sources []Source) {
	for _, s := range sources {
		_ = s.Close()
	}
}

// SourceNames returns the names of the sources that opened, in configuration
// order. The returned slice is a copy. A source that failed to build appears in
// SkippedSources instead.
func (c *Client) SourceNames() []string {
	names := make([]string, len(c.sources))
	for i, src := range c.sources {
		names[i] = src.Name()
	}
	return names
}

// Lookup queries sources in order and returns the first result found.
// If every source reports a miss, it returns a zero Result and ErrNotFound.
// IPv4-mapped IPv6 addresses are unmapped before lookup.
// Lookup checks ctx before each source and returns the context error instead of
// trying the remaining sources; it does not interrupt a source already running.
func (c *Client) Lookup(ctx context.Context, addr netip.Addr) (Result, error) {
	addr = addr.Unmap()

	for _, src := range c.sources {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		result, err := src.Lookup(ctx, addr)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return Result{}, fmt.Errorf("%s: %w", src.Name(), err)
		}

		return result, nil
	}

	return Result{}, ErrNotFound
}

// LookupAll queries all sources and returns every result found.
// If no source has a matching record and no source returned an error, it
// returns a nil result slice and ErrNotFound. ErrNotFound from individual
// sources is skipped; other source errors are joined. If ctx is cancelled,
// LookupAll stops querying and joins the context error.
func (c *Client) LookupAll(ctx context.Context, addr netip.Addr) ([]Result, error) {
	addr = addr.Unmap()

	var results []Result
	errs := make([]error, 0, len(c.sources))
	for _, src := range c.sources {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		result, err := src.Lookup(ctx, addr)
		if err != nil {
			if !errors.Is(err, ErrNotFound) {
				errs = append(errs, fmt.Errorf("%s: %w", src.Name(), err))
			}
			continue
		}

		results = append(results, result)
	}

	if len(results) == 0 && len(errs) == 0 {
		return nil, ErrNotFound
	}
	return results, errors.Join(errs...)
}

// LookupFrom queries a specific named source.
// If that source has no matching record, it returns a zero Result and ErrNotFound
// (wrapped with the source name).
// LookupFrom checks ctx before querying the named source; the client does not
// interrupt a lookup already in progress.
func (c *Client) LookupFrom(ctx context.Context, sourceName string, addr netip.Addr) (Result, error) {
	target := c.sourceByName[sourceName]
	if target == nil {
		return Result{}, fmt.Errorf("%w: %q", ErrSourceNotConfigured, sourceName)
	}

	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	addr = addr.Unmap()

	result, err := target.Lookup(ctx, addr)
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", target.Name(), err)
	}

	return result, nil
}

// Close closes all sources and purges any per-source caches.
// It is safe to call Close multiple times; subsequent calls return the same
// error as the first and do not close sources again. Close must not be called
// concurrently with SourceNames or a lookup method.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		errs := make([]error, 0, len(c.sources))
		for _, src := range c.sources {
			errs = append(errs, src.Close())
		}

		c.sources = nil
		c.sourceByName = nil

		c.closeErr = errors.Join(errs...)
	})
	return c.closeErr
}
