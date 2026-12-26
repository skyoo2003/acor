// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"sync"

	matchengine "github.com/skyoo2003/acor/internal/engine"
)

type trieCache struct {
	mu     sync.RWMutex
	load   *cacheLoad // in progress, or nil
	engine *matchengine.Engine
	valid  bool
	// version is the stored version engine was built from. See invalidateUnless.
	version int64
	// generation counts invalidations, so a load can tell whether one arrived
	// after it read Redis. See set.
	generation uint64
	// selfSkip holds the IDs this instance published, so the listener can skip
	// the invalidation the publisher already applied. See selfSkipSet.
	selfSkip selfSkipSet
}

// cacheLoad is a load that other readers wait for. err is set before done closes, and
// stays nil when only the loading caller's ctx ended.
type cacheLoad struct {
	done chan struct{}
	err  error
}

// joinLoad returns the load in progress, or starts one that the caller must run and
// pass to finishLoad.
func (c *trieCache) joinLoad() (load *cacheLoad, started bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.load != nil {
		return c.load, false
	}
	c.load = &cacheLoad{done: make(chan struct{})}
	return c.load, true
}

func (c *trieCache) finishLoad(load *cacheLoad) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load = nil
	close(load.done)
}

// buildKeywordEngine builds the match engine used where no Preset was chosen: V1,
// and V2 with or without EnableCache.
func buildKeywordEngine(keywords []string) *matchengine.Engine {
	set := make(map[string]struct{}, len(keywords))
	for _, kw := range keywords {
		set[kw] = struct{}{}
	}
	return buildEngine(PresetBalanced, set)
}

func (c *trieCache) invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.valid = false
	c.generation++
}

// invalidateUnless is invalidate for a poll that found version stored. It leaves an
// already invalid cache alone, so polls cannot keep outrunning a slow load.
func (c *trieCache) invalidateUnless(version int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.valid && c.version != version {
		c.valid = false
		c.generation++
	}
}

// beginLoad returns the generation to pass to set. Call it before reading Redis.
func (c *trieCache) beginLoad() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.generation
}

// set installs an engine built from data read after beginLoad returned generation.
// An invalidation since then means the data may already be stale, and no later
// message would say so, so the cache stays invalid and the next read loads again.
func (c *trieCache) set(engine *matchengine.Engine, version int64, generation uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.engine = engine
	c.version = version
	c.valid = c.generation == generation
}

// getEngine returns the cached match engine and whether the cache is valid.
// The engine is immutable after set() (replaced atomically on reload), so the
// caller may use the returned engine concurrently without additional locking.
func (c *trieCache) getEngine() (*matchengine.Engine, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.engine, c.valid
}
