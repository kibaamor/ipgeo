// Package ipgeo resolves IP addresses with one or more geolocation sources.
//
// Build a source with MMDB, IPDB, XDB, IP2Location, or Wrap, optionally
// decorate it with Singleflight and Cache, then open a [Client] with one or
// more source creators. Query the client with Lookup, LookupAll, or
// LookupFrom. Each query method accepts a [context.Context]; cancellation is
// checked before each source, not inside a running source.
//
// A Client is safe for concurrent use: every lookup method, SourceNames, and
// SkippedSources may run concurrently. Close is idempotent and safe from
// concurrent goroutines, but must not be called concurrently with SourceNames or
// a lookup method.
//
// Open skips a creator that fails to build instead of failing as a whole: the
// client starts with the sources that opened, and Client.SkippedSources reports the
// rest. When no creator builds, Open returns ErrNoUsableSources wrapping each cause.
//
// Errors are sentinels for use with errors.Is: Open returns ErrNoSources,
// ErrDuplicateSource, or ErrNoUsableSources; Lookup returns ErrNotFound when
// every source reports a miss; LookupAll returns it only when no source found a
// record and none failed; LookupFrom returns ErrSourceNotConfigured or
// ErrNotFound.
package ipgeo
