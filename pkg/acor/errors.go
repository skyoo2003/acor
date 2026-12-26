// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"errors"
	"fmt"
)

var (
	// ErrEmptyKeyword reports an empty or whitespace-only keyword inside a batch.
	// AddMany and RemoveMany return it directly in BatchModeTransactional and record
	// it in BatchResult.Failed in BatchModeBestEffort.
	//
	// The single-keyword Add and Remove do not return it: an empty keyword there is a
	// no-op reporting (0, nil), because there is no partial batch to abort. Check the
	// count rather than errors.Is on those two.
	ErrEmptyKeyword = errors.New("keyword cannot be empty")
	// ErrInvalidKeyword is returned when a case-sensitive collection is given a keyword
	// that is not valid UTF-8. The stored JSON cannot represent one: it would come back
	// as a different keyword that matches unrelated text. Without CaseSensitive,
	// lowercasing already replaces invalid bytes with U+FFFD in keywords and text alike.
	ErrInvalidKeyword = errors.New("keyword is not valid UTF-8")
	// ErrCollectionMissing is returned by V2 reads and writes when the collection's
	// data is gone from Redis, through eviction, expiry, or a DEL. Create and Flush
	// always leave a trie key behind, so its absence is lost data and not an empty
	// dictionary. Restore the data, or call Flush or Create to start empty.
	//
	// It is not returned while V1 keywords exist: a collection opened with SchemaV2
	// before its migration still reads as empty.
	ErrCollectionMissing = errors.New("collection data is missing from Redis")
	// ErrInvalidChunkSize is returned when ParallelOptions.ChunkSize is <= 0.
	ErrInvalidChunkSize = errors.New("chunk size must be positive")
	// ErrCacheRequiresV2 is returned when cache is enabled with V1 schema, whether
	// selected or detected (see AhoCorasickArgs.SchemaVersion).
	// Cache functionality requires V2 schema for Pub/Sub invalidation support.
	ErrCacheRequiresV2 = errors.New("local cache requires V2 schema")
	// ErrConcurrencyConflict is returned when a V2 write kept losing an optimistic
	// locking race until its retries ran out. A single lost race does not surface: the
	// write retries internally with backoff first, so seeing this means contention
	// outlasted the whole ramp.
	//
	// Every V2 write path retries this way, batches included. AddMany and RemoveMany
	// surface the exhausted conflict the way they surface any write error: wrapped in
	// the returned error in BatchModeTransactional, recorded in BatchResult.Failed in
	// BatchModeBestEffort. Use errors.Is rather than == either way.
	//
	// Retrying at the call site is therefore not a quick second attempt — the quick
	// attempts already happened. Slow the writer down or reduce the number of
	// concurrent writers to the collection.
	ErrConcurrencyConflict = errors.New("concurrency conflict - please retry")
	// ErrPresetRequiresRedis is returned when a Preset is specified without
	// any Redis address.
	ErrPresetRequiresRedis = errors.New("Preset requires a Redis address")
	// ErrPresetRequiresV2 is returned when a Preset is set with SchemaVersion=1, or
	// with SchemaVersion=0 on a collection still stored in V1.
	ErrPresetRequiresV2 = errors.New("Preset engine requires V2 schema")
	// ErrSuggestRequiresRedis is returned when Suggest/SuggestIndex is called in
	// preset mode, which doesn't support prefix-based suggestions.
	ErrSuggestRequiresRedis = errors.New("suggest requires Redis-backed mode without Preset")
	// ErrMigrationRequiresRedis is returned when MigrateV1ToV2 or RollbackToV1 is
	// called in preset mode. Migration walks the collection's V1 keys directly,
	// which preset mode never opens: it always speaks V2 and serves reads from its
	// local engine. Migrate with an instance created without a Preset.
	ErrMigrationRequiresRedis = errors.New("schema migration requires Redis-backed mode without Preset")
	// ErrNilArgs is returned when Create or CreateContext is called with nil args.
	// Name is required, so there is no meaningful all-defaults configuration.
	ErrNilArgs = errors.New("args must not be nil")
	// ErrCacheWithPreset is returned when EnableCache is combined with a Preset.
	// Preset mode already answers reads from a local engine kept fresh by the same
	// Pub/Sub invalidation, so the trie cache would be a redundant second copy.
	ErrCacheWithPreset = errors.New("EnableCache cannot be combined with Preset")
	// ErrV1ReadOnly is returned by Add and Remove on a V1 collection, and by writes of
	// an instance still open as V2 after RollbackToV1. V1 is
	// deprecated and takes no new data: the schema spreads a collection over one key
	// per prefix, suffix, output, and node, and keeping two write paths alive means
	// every change has to be correct in both.
	//
	// Reads, Suggest, Info, and Flush still work, and MigrateV1ToV2 converts the
	// collection in place — which is the supported way forward.
	ErrV1ReadOnly = errors.New("V1 collections are read-only; migrate with MigrateV1ToV2")
)

// OperationError represents an error that occurred during an automaton operation.
// It includes context about the operation, keyword, schema version, and underlying error.
type OperationError struct {
	// Op is the name of the operation that failed (e.g., "add", "remove", "find").
	Op string
	// Keyword is the keyword being processed, if applicable.
	Keyword string
	// Schema is the schema version in use when the error occurred.
	Schema int
	// Err is the underlying error that caused this operation error.
	Err error
}

// Error returns a formatted error message including operation context.
func (e *OperationError) Error() string {
	if e.Keyword != "" {
		return fmt.Sprintf("%s(%q, schema=%d): %v", e.Op, e.Keyword, e.Schema, e.Err)
	}
	return fmt.Sprintf("%s(schema=%d): %v", e.Op, e.Schema, e.Err)
}

// Unwrap returns the underlying error for use with errors.Is and errors.As.
func (e *OperationError) Unwrap() error { return e.Err }

// RedisError represents an error that occurred during a Redis operation.
// It includes the operation type, key, and underlying error.
type RedisError struct {
	// Op is the Redis operation that failed (e.g., "HGET", "SADD").
	Op string
	// Key is the Redis key involved in the failed operation.
	Key string
	// Err is the underlying error from the Redis client.
	Err error
}

// Error returns a formatted Redis error message.
func (e *RedisError) Error() string {
	return fmt.Sprintf("redis %s on key %q: %v", e.Op, e.Key, e.Err)
}

// Unwrap returns the underlying error for use with errors.Is and errors.As.
func (e *RedisError) Unwrap() error { return e.Err }

func newOperationError(op string, schema int, err error) error {
	return &OperationError{Op: op, Schema: schema, Err: err}
}

func newRedisError(op, key string, err error) error {
	return &RedisError{Op: op, Key: key, Err: err}
}
