// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	redis "github.com/redis/go-redis/v9"

	matchengine "github.com/skyoo2003/acor/internal/engine"
)

// redisBackedAC is a Redis-backed Aho-Corasick automaton that combines the
// persistence of Redis (V2 schema) with the speed of a local preset-optimized
// automaton. Writes go to Redis atomically (Lua scripts with optimistic
// locking); reads hit the local automaton (no Redis I/O on the hot path).
//
// Cross-instance invalidation uses Redis Pub/Sub so that every instance
// rebuilds its local automaton when another instance mutates the data.
type redisBackedAC struct {
	mu sync.RWMutex
	// engine is the last one built. serving is the same engine while it is current
	// and nil once it is stale, so warm reads need one atomic load and never touch
	// mu, whose reader count is itself contended. Both change only under mu.
	engine        *matchengine.Engine
	serving       atomic.Pointer[matchengine.Engine]
	preset        Preset
	caseSensitive bool
	name          string

	storage     kvStorage
	redisClient redis.UniversalClient

	keywordSet   map[string]struct{}
	localVersion int64
	pollInterval time.Duration

	stats *cacheStats

	selfSkip   selfSkipSet
	reload     *presetReload
	generation uint64
	pubsub     subscription
	stopCh     chan struct{}
	ctx        context.Context
	cancel     context.CancelFunc
	closeOnce  sync.Once
	closed     int32
}

// presetReload is protected by mu; closing done publishes engine and err to its waiters.
type presetReload struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	// generation was current when the job started, before it read Redis.
	generation uint64
	engine     *matchengine.Engine
	err        error
}

// newRedisBacked creates a Redis-backed Aho-Corasick engine. It loads the
// current keywords from Redis, builds the local automaton, and starts a
// Pub/Sub listener for cross-instance invalidation.
func newRedisBacked(ctx context.Context, args *AhoCorasickArgs) (*redisBackedAC, error) {
	if args == nil {
		return nil, ErrNilArgs
	}
	if strings.Contains(args.Name, ":") {
		return nil, ErrInvalidName
	}

	preset := args.Preset
	if preset == PresetNone || preset == presetDefault {
		preset = PresetBalanced
	}

	redisClient, err := newRedisClient(args)
	if err != nil {
		return nil, err
	}

	needsInit := true
	if args.SchemaVersion == 0 {
		var schema int
		schema, needsInit, err = detectSchema(ctx, redisClient, args.Name)
		if err == nil && schema == SchemaV1 {
			err = ErrPresetRequiresV2
		}
		if err != nil {
			_ = redisClient.Close()
			return nil, err
		}
	}

	storage := newRedisStorage(redisClient)
	// Background, not ctx: ctx is the construction context (see CreateContext) and
	// may be request-scoped, while acCtx drives the listener and poller until Close.
	// Deriving it from ctx would stop them the moment the caller's request ended.
	acCtx, acCancel := context.WithCancel(context.Background())

	ac := &redisBackedAC{
		engine:        matchengine.New(enginePreset(preset)),
		preset:        preset,
		caseSensitive: args.CaseSensitive,
		name:          args.Name,
		storage:       storage,
		redisClient:   redisClient,
		keywordSet:    make(map[string]struct{}),
		stats:         &cacheStats{},
		pollInterval:  args.InvalidationPollInterval,
		ctx:           acCtx,
		cancel:        acCancel,
	}
	// Set before startListener shares the set with the listener goroutine;
	// selfSkipSet reads it without synchronization. Zero means the default.
	ac.selfSkip.cleanupEvery = args.SelfInvalidationCleanupInterval

	if needsInit {
		if err = initV2Trie(ctx, redisClient, args.Name); err != nil {
			acCancel()
			_ = storage.Close()
			return nil, err
		}
	}

	// Subscribe before reading, or a write in between would never be noticed.
	if err = ac.startListener(ctx); err != nil {
		acCancel()
		_ = storage.Close()
		return nil, fmt.Errorf("pub/sub setup failed: %w", err)
	}

	ac.mu.RLock()
	generation := ac.generation
	ac.mu.RUnlock()
	engine, err := ac.reloadFromRedis(ctx, generation)
	if err != nil {
		_ = ac.Close()
		return nil, err
	}
	// An invalidation during the load leaves the instance stale. Info still reports
	// what was loaded, as it does for any other stale instance.
	ac.mu.Lock()
	ac.engine = engine
	ac.mu.Unlock()

	if ac.pollInterval > 0 {
		go pollEvery(ac.ctx, ac.stopCh, ac.pollInterval, ac.pollVersion)
	}

	return ac, nil
}

// Close stops the Pub/Sub listener and closes the Redis connection.
func (ac *redisBackedAC) Close() error {
	var closeErr error
	ac.closeOnce.Do(func() {
		atomic.StoreInt32(&ac.closed, 1)
		ac.cancel()
		if ac.stopCh != nil {
			close(ac.stopCh)
		}
		if ac.pubsub != nil {
			_ = ac.pubsub.Close()
		}
		closeErr = ac.storage.Close()
	})
	return closeErr
}

// --- internal helpers ---

// buildEngine returns a freshly built engine for the given keyword set. The
// engine is replaced (not mutated in place) on every rebuild so that a pointer
// from loadEngine stays immutable after a rebuild — this is what makes
// lock-free scanning (loadEngine) and long-running streaming safe.
func buildEngine(preset Preset, keywordSet map[string]struct{}) *matchengine.Engine {
	e := matchengine.New(enginePreset(preset))
	e.Build(keywordSet)
	return e
}

// prepareSnapshot builds an immutable engine without holding the state lock.
func (ac *redisBackedAC) prepareSnapshot(snap *trieSnapshot) (map[string]struct{}, *matchengine.Engine) {
	keywords := make(map[string]struct{}, len(snap.Keywords))
	for _, kw := range snap.Keywords {
		keywords[kw] = struct{}{}
	}
	start := time.Now()
	engine := buildEngine(ac.preset, keywords)
	ac.stats.recordRebuild(time.Since(start))
	return keywords, engine
}

// loadEngine returns an immutable engine snapshot for the current keyword set,
// refreshing from Redis first if the local copy is stale. The returned engine is
// never mutated after this point (rebuilds swap in a new one), so the caller may
// scan it without holding ac.mu.
func (ac *redisBackedAC) loadEngine(ctx context.Context) (*matchengine.Engine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if e := ac.serving.Load(); e != nil {
		ac.stats.hit()
		return e, nil
	}
	return ac.awaitReload(ctx)
}

// reloadFromRedis fetches and builds outside the state lock. A local write or an
// invalidation since generation makes the engine ineligible for later calls, so it is
// then returned without being installed.
func (ac *redisBackedAC) reloadFromRedis(ctx context.Context, generation uint64) (*matchengine.Engine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snap, err := readKeywordSnapshot(ctx, ac.storage, ac.name)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keywords, engine := ac.prepareSnapshot(snap)
	ac.mu.Lock()
	defer ac.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ac.generation == generation {
		ac.engine = engine
		ac.keywordSet = keywords
		ac.localVersion = snap.Version
		ac.serving.Store(engine)
		ac.generation++
	}
	return engine, nil
}

func (ac *redisBackedAC) markStale() {
	ac.mu.Lock()
	ac.serving.Store(nil)
	ac.generation++
	ac.mu.Unlock()
}

// awaitReload joins the shared reload, starting it if none is running.
//
// An invalidation during a reload does not restart it, or frequent writes would keep
// reads waiting forever. Its engine still answers the calls that were made before that
// invalidation. A later call needs newer data and waits for the next reload, which
// always starts late enough, so a call waits for two at most.
func (ac *redisBackedAC) awaitReload(ctx context.Context) (*matchengine.Engine, error) {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	if e := ac.serving.Load(); e != nil {
		ac.stats.hit()
		return e, nil
	}
	ac.stats.miss()
	called := ac.generation
	for {
		work := ac.joinReload()
		ac.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-ac.ctx.Done():
		case <-work.done:
		}
		ac.mu.Lock()
		ac.leaveReload(work)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := ac.ctx.Err(); err != nil {
			return nil, err
		}
		if work.err != nil {
			return nil, work.err
		}
		if work.generation >= called {
			return work.engine, nil
		}
		if e := ac.serving.Load(); e != nil {
			return e, nil
		}
	}
}

// joinReload and leaveReload require mu.
func (ac *redisBackedAC) joinReload() *presetReload {
	work := ac.reload
	if work == nil {
		workCtx, cancel := context.WithCancel(ac.ctx) //nolint:gosec // Ownership transfers to work; completion or the final waiter calls cancel.
		work = &presetReload{done: make(chan struct{}), cancel: cancel, generation: ac.generation}
		ac.reload = work
		go ac.runReload(workCtx, work)
	}
	work.waiters++
	return work
}

func (ac *redisBackedAC) leaveReload(work *presetReload) {
	work.waiters--
	if work.waiters == 0 {
		work.cancel()
		if ac.reload == work {
			ac.reload = nil
		}
	}
}

func (ac *redisBackedAC) runReload(ctx context.Context, work *presetReload) {
	engine, err := ac.reloadFromRedis(ctx, work.generation)
	ac.mu.Lock()
	defer ac.mu.Unlock()
	if err != nil && ctx.Err() == nil {
		ac.stats.reloadFailure()
	}
	work.engine, work.err = engine, err
	if ac.reload == work {
		ac.reload = nil
	}
	close(work.done)
	work.cancel()
}

// --- Pub/Sub ---

// publishRetryAttempts / publishRetryBackoff give the fire-and-forget invalidation
// PUBLISH a few tries before giving up, so a single transient blip does not drop a
// whole batch's cross-node notification. The version poller (InvalidationPollInterval)
// is the durable safety net; this just narrows the transient-failure window.
const (
	publishRetryAttempts = 3
	publishRetryBackoff  = 10 * time.Millisecond
)

func (ac *redisBackedAC) startListener(ctx context.Context) error {
	ac.stopCh = make(chan struct{})

	// Bind the counters once, as AhoCorasick.startCacheListener does: the callback
	// runs on its own goroutine, so reading the field live would race anything that
	// reassigns it (the stats benchmark switches recording off that way).
	stats := ac.stats
	pubsub, err := subscribeInvalidations(ctx, ac.ctx, ac.storage, ac.name, ac.stopCh, func(payload string) {
		ac.handleInvalidation(stats, payload)
	})
	if err != nil {
		return err
	}

	ac.pubsub = pubsub
	return nil
}

func (ac *redisBackedAC) handleInvalidation(stats *cacheStats, payload string) {
	if !foreignInvalidation(payload, ac.name, &ac.selfSkip, stats) {
		return
	}
	ac.markStale()
}

// pollVersion marks the engine stale if Redis holds a version other than the one
// last loaded locally. A transient read error is ignored; the next tick retries.
func (ac *redisBackedAC) pollVersion() {
	version, err := readTrieVersion(ac.ctx, ac.storage, ac.name)
	if err != nil {
		if ac.ctx.Err() == nil {
			ac.stats.pollFailure()
		}
		return
	}
	ac.mu.Lock()
	defer ac.mu.Unlock()
	// Repeated polls must not invalidate a reload already in progress. Otherwise
	// a build slower than the poll interval could be retried forever.
	if version != ac.localVersion && ac.serving.Load() != nil {
		ac.serving.Store(nil)
		ac.generation++
	}
}

// afterWrite tells peers about a write that changed something, or may have.
func (ac *redisBackedAC) afterWrite(ctx context.Context, changed int, err error) {
	unknown := commitUnknown(err)
	if unknown {
		ac.markStale()
	}
	if unknown || changed > 0 {
		ac.publishInvalidate(ctx)
	}
}

func (ac *redisBackedAC) publishInvalidate(ctx context.Context) {
	ctx, cancel := invalidationContext(ctx)
	defer cancel()
	channel := invalidateChannelPrefix + ac.name
	msgID := newInvalidationID()
	payload := invalidationPayload(ac.name, msgID)

	ac.selfSkip.add(msgID)

	var err error
	for attempt := 0; attempt < publishRetryAttempts; attempt++ {
		if err = ac.storage.Publish(ctx, channel, payload); err == nil {
			break
		}
		if attempt == publishRetryAttempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			// Undelivered: drop the self-skip entry so it does not linger, then stop.
			ac.selfSkip.forget(msgID)
			return
		case <-time.After(publishRetryBackoff):
		}
	}
	if err != nil {
		ac.selfSkip.forget(msgID)
	}
}
