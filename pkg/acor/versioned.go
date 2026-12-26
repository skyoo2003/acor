// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	redis "github.com/redis/go-redis/v9"

	matchengine "github.com/skyoo2003/acor/internal/engine"
)

// Version is an opaque, collection-bound token. Only equality is meaningful.
type Version string

const (
	v3BucketCount     = 4096
	v3IDLength        = 32
	v3PollDefault     = 30 * time.Second
	v3LeaseDefault    = 5 * time.Minute
	v3WaitPoll        = 10 * time.Millisecond
	v3CleanupTimeout  = 5 * time.Second
	v3CleanupGrace    = 250 * time.Millisecond
	v3PairLength      = 2
	v3MillisPerSecond = 1000
	v3PageHint        = 1024
	v3DebounceDefault = 20 * time.Millisecond
	v3RetryMin        = 250 * time.Millisecond
)

var (
	// ErrVersionedClosed means the collection or snapshot was closed.
	ErrVersionedClosed = errors.New("acor: versioned handle closed")
	// ErrLeaseExpired means a generation can no longer be safely read.
	ErrLeaseExpired = errors.New("acor: generation lease expired")
	// ErrMaintenance means Prune currently excludes new readers and writers.
	ErrMaintenance = errors.New("acor: collection maintenance in progress")
	// ErrCasePolicy means the stored case policy differs from the requested one.
	ErrCasePolicy = errors.New("acor: collection case policy mismatch")
	// ErrInvalidVersion means a token is malformed or belongs to another collection.
	ErrInvalidVersion = errors.New("acor: invalid collection version")
	// ErrCommitUnknown means the commit response was lost; inspect OperationID using ResolveOperation.
	ErrCommitUnknown = errors.New("acor: commit outcome unknown")
	// ErrVersionedCorrupt means immutable stored data failed validation.
	ErrVersionedCorrupt = errors.New("acor: corrupt versioned data")
)

// VersionedOptions configures V3. Redis supplies connection fields and Name only;
// legacy schema, cache and engine options in Redis are ignored.
type VersionedOptions struct {
	Redis         AhoCorasickArgs
	CaseSensitive bool
	Preset        Preset
	// ShardCount selects storage for new collections: 0 or 1 keeps legacy V3.
	// Larger counts must be powers of two, up to 256. Existing layouts are retained.
	ShardCount uint16
	// ShardConcurrency bounds shard work; 0 uses the smaller of GOMAXPROCS and
	// the shard count. Negative values are invalid.
	ShardConcurrency int
	// DeltaSearch is retained for source compatibility; V3 serves complete generations.
	DeltaSearch bool
	// PollInterval defaults to 30 seconds; negative values are invalid.
	PollInterval time.Duration
	// RefreshDebounce coalesces bursts before a build, default 20ms. Negative values are invalid.
	// The fixed window is not extended by incoming events, so continuous writes cannot starve refresh.
	RefreshDebounce time.Duration
	// LeaseDuration defaults to five minutes; LeaseRefresh defaults to one minute.
	LeaseDuration time.Duration
	LeaseRefresh  time.Duration
}

// VersionedStatus describes locally observed storage and engine state.
type VersionedStatus struct {
	ActiveVersion      Version
	ServingVersion     Version
	Building           bool
	BuildStarted       time.Time
	BuildDuration      time.Duration
	LastError          string
	LastRefreshSuccess time.Time
	LastRefreshFailure time.Time
	RefreshFailures    uint64
	ActiveLeases       int
	// DownloadedBuckets and ReusedBuckets describe the most recent successful build.
	DownloadedBuckets int
	ReusedBuckets     int
	// CompletedBuilds counts successful engines installed by this instance.
	CompletedBuilds uint64
	DeltaSearch     bool
	DeltaKeywords   int
	// LayoutVersion and ShardCount describe the locally observed storage layout.
	LayoutVersion uint16
	ShardCount    uint16
	// DownloadedShards counts changed shard engines, including newly empty shards;
	// ReusedShards counts unchanged engines in the most recent successful build.
	DownloadedShards int
	ReusedShards     int
	// RefreshingShards counts shards being refreshed; FailedShard is -1 if none.
	RefreshingShards int
	FailedShard      int
}

// WriteResult describes an atomic commit. OperationID remains available on an
// ambiguous commit error; never automatically reapply that operation.
type WriteResult struct {
	PreviousVersion Version
	Version         Version
	OperationID     string
	Added           int
	Removed         int
}

type v3Manifest struct {
	Version  Version
	Sequence uint64
	Buckets  [v3BucketCount]v3Bucket
	Count    int
	global   *v3GlobalManifest
}
type v3Bucket struct {
	Chunks   []string
	Count    int
	Checksum string
	shard    uint16
	sharded  bool
}
type v3Engine struct {
	engine   *matchengine.Engine
	shards   []*matchengine.Engine
	version  Version
	sequence uint64
	manifest *v3Manifest
	buckets  *[v3BucketCount][]string
}

// VersionedCollection owns a V3 dictionary and a background engine refresher.
// Writes commit to Redis before local search changes. Use WaitForVersion when
// read-after-write behavior is required. Close releases its Redis connection.
type VersionedCollection struct {
	client    redis.UniversalClient
	opts      VersionedOptions
	prefix    string
	id        string
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	closed    atomic.Bool
	current   atomic.Pointer[v3Engine]
	refreshMu sync.Mutex
	mu        sync.Mutex
	status    VersionedStatus
	leases    map[*v3Lease]struct{}
	wake      chan struct{}
	// abandoned holds the IDs of lease requests without a reply, and when they were
	// sent. Redis may have granted them. Guarded by mu.
	abandoned map[string]time.Time
	// unreleased holds closed leases that may still be in Redis. Guarded by mu.
	unreleased []*v3Lease
	cleanup    chan struct{}
}

func v3ID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func v3Hash(b []byte) string                       { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func (v *VersionedCollection) key(s string) string { return v.prefix + s }
func (v *VersionedCollection) valid(t Version) bool {
	s := string(t)
	return strings.HasPrefix(s, v.id+".") && len(s) == len(v.id)+1+v3IDLength
}
func (v *VersionedCollection) check(ctx context.Context) error {
	if v.closed.Load() {
		return ErrVersionedClosed
	}
	return ctx.Err()
}

// OpenVersioned creates or opens a V3 collection and builds its first engine.
// ctx bounds initialization, not the returned collection's lifetime.
func OpenVersioned(ctx context.Context, opts *VersionedOptions) (*VersionedCollection, error) {
	o, err := versionedOptions(opts)
	if err != nil {
		return nil, err
	}
	// A digest hash tag prevents braces in user names from splitting Cluster slots.
	client, err := newRedisClient(&o.Redis)
	if err != nil {
		return nil, err
	}
	bg, cancel := context.WithCancel(context.Background())
	v := &VersionedCollection{
		client: client, opts: o, prefix: "{acor-v3-" + v3Hash([]byte(o.Redis.Name)) + "}:",
		ctx: bg, cancel: cancel, leases: make(map[*v3Lease]struct{}), wake: make(chan struct{}, 1),
		abandoned: make(map[string]time.Time), cleanup: make(chan struct{}, 1),
	}
	if err = v.initialize(ctx); err != nil {
		cancel()
		_ = client.Close()
		return nil, err
	}
	v.wg.Add(1)
	go v.renewLoop()
	if err = v.refresh(ctx); err != nil {
		_ = v.Close()
		return nil, err
	}
	v.wg.Add(1)
	go v.refreshLoop()
	return v, nil
}

func (v *VersionedCollection) initialize(ctx context.Context) error {
	id := v3ID()
	token := Version(id + "." + v3ID())
	data, layout, err := v.initialManifest(ctx, token)
	if err != nil {
		return err
	}
	const script = `
 -- Any survivor means the rest was lost, by eviction for example. Leaving meta
 -- missing makes HMGET return nils, which the caller reports as corruption.
 if redis.call('EXISTS',KEYS[1],KEYS[2],KEYS[4])==0 then
 redis.call('HSET',KEYS[1],'id',ARGV[1],'case',ARGV[2],'layout',ARGV[5],'shards',ARGV[6])
 redis.call('SET',KEYS[2],ARGV[3])
 redis.call('SET',KEYS[3],ARGV[4])
 redis.call('SET',KEYS[5],'1')
 local t=redis.call('TIME'); redis.call('ZADD',KEYS[4],t[1],ARGV[3])
 end
 return redis.call('HMGET',KEYS[1],'id','case','layout','shards')`
	keys := []string{v.key("meta"), v.key("active"), v.key("gen:" + string(token)), v.key("generations"), v.key("committed:" + string(token))}
	r, err := v.client.Eval(ctx, script, keys, id, fmt.Sprint(v.opts.CaseSensitive), string(token), data,
		layout.Version, layout.ShardCount).Slice()
	if err != nil {
		return err
	}
	if len(r) != 4 || r[0] == nil {
		return ErrVersionedCorrupt
	}
	v.id = fmt.Sprint(r[0])
	if fmt.Sprint(r[1]) != fmt.Sprint(v.opts.CaseSensitive) {
		return ErrCasePolicy
	}
	layout, err = v3StoredLayout(r[2], r[3])
	if err != nil {
		return err
	}
	v.status.LayoutVersion = layout.Version
	v.status.ShardCount = layout.ShardCount
	v.status.FailedShard = -1
	return nil
}

// Status returns local observations without Redis I/O.
func (v *VersionedCollection) Status() VersionedStatus {
	v.mu.Lock()
	defer v.mu.Unlock()
	status := v.status
	status.ActiveLeases = len(v.leases)
	return status
}
func (v *VersionedCollection) signal() {
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

func (v *VersionedCollection) refresh(ctx context.Context) (err error) {
	v.refreshMu.Lock()
	defer v.refreshMu.Unlock()
	defer func() { v.recordRefreshResult(err) }()
	if checkErr := v.check(ctx); checkErr != nil {
		return checkErr
	}
	active, err := v.client.Get(ctx, v.key("active")).Result()
	if err != nil {
		return err
	}
	v.mu.Lock()
	v.status.ActiveVersion = Version(active)
	v.mu.Unlock()
	if e := v.current.Load(); e != nil && e.version == Version(active) {
		return nil
	}
	s, err := v.Snapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close(ctx) }()
	v.mu.Lock()
	v.status.ActiveVersion = s.Version()
	v.mu.Unlock()
	if e := v.current.Load(); e != nil && e.version == s.Version() {
		return nil
	}
	start := time.Now()
	changed, reusedShards := v.generationShardCounts(s.manifest)
	v.mu.Lock()
	v.status.Building = true
	v.status.BuildStarted = start
	v.status.RefreshingShards = changed
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		v.status.Building = false
		v.status.RefreshingShards = 0
		v.status.BuildDuration = time.Since(start)
		v.mu.Unlock()
	}()
	buckets, downloaded, reused, err := v.engineBuckets(ctx, s)
	if err != nil {
		return err
	}
	e, shards, err := v.buildGeneration(ctx, s, buckets)
	if err != nil {
		return err
	}
	if checkErr := s.lease.check(ctx); checkErr != nil {
		return checkErr
	}
	if checkErr := v.check(ctx); checkErr != nil {
		return checkErr
	}
	v.installEngine(s, e, shards, buckets, downloaded, reused, changed, reusedShards)
	return nil
}

func (v *VersionedCollection) recordRefreshResult(err error) {
	if v.ctx.Err() != nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if err == nil {
		v.status.LastError = ""
		v.status.FailedShard = -1
		return
	}
	v.status.LastError = err.Error()
	v.status.LastRefreshFailure = time.Now()
	v.status.RefreshFailures++
	v.status.FailedShard = -1
	var failure *v3ShardError
	if errors.As(err, &failure) {
		v.status.FailedShard = failure.shard
	}
}

// Shard failures retain their cause for errors.Is and identify the unavailable
// part of a candidate without exposing or installing any partial generation.
type v3ShardError struct {
	shard int
	err   error
}

func (e *v3ShardError) Error() string { return fmt.Sprintf("acor: shard %d: %v", e.shard, e.err) }
func (e *v3ShardError) Unwrap() error { return e.err }

func (v *VersionedCollection) generationShardCounts(m *v3Manifest) (changed, reused int) {
	if m.global == nil {
		return 1, 0
	}
	previous := v.current.Load()
	for shard := range m.global.Shards {
		if reusableShard(previous, m.global, shard) {
			reused++
		} else {
			changed++
		}
	}
	return changed, reused
}

func (v *VersionedCollection) installEngine(s *Snapshot, e *matchengine.Engine, shards []*matchengine.Engine,
	buckets *[v3BucketCount][]string, downloaded, reused, downloadedShards, reusedShards int) {
	v.mu.Lock()
	v.current.Store(&v3Engine{engine: e, shards: shards, version: s.Version(), sequence: s.manifest.Sequence, manifest: s.manifest, buckets: buckets})
	v.status.ServingVersion = s.Version()
	layout := v3ManifestLayout(s.manifest)
	v.status.LayoutVersion = layout.Version
	v.status.ShardCount = layout.ShardCount
	v.status.LastError = ""
	v.status.LastRefreshSuccess = time.Now()
	v.status.DownloadedBuckets = downloaded
	v.status.ReusedBuckets = reused
	v.status.DownloadedShards = downloadedShards
	v.status.ReusedShards = reusedShards
	v.status.FailedShard = -1
	v.status.CompletedBuilds++
	v.status.DeltaSearch = false
	v.status.DeltaKeywords = 0
	v.mu.Unlock()
}
func (v *VersionedCollection) refreshLoop() {
	defer v.wg.Done()
	sub := v.client.Subscribe(v.ctx, v.key("events"))
	defer func() { _ = sub.Close() }()
	// Subscription messages wake the loop too: a write may have been missed while
	// the connection was down.
	ch := sub.ChannelWithSubscriptions()
	ticker := time.NewTicker(v.opts.PollInterval)
	defer ticker.Stop()
	var retry <-chan time.Time
	retryDelay := v3RetryMin
	for {
		select {
		case <-v.ctx.Done():
			return
		case <-ticker.C:
		case <-retry:
		case <-v.cleanup:
			// Redis just failed to answer, so give it the usual delay.
			if retry == nil {
				retry = time.After(retryDelay)
			}
			continue
		case <-v.wake:
		case _, ok := <-ch:
			if !ok {
				ch = nil
			}
		}
		if !v.debounce(ch) {
			return
		}
		if v.refresh(v.ctx) == nil && v.releaseAbandoned(v.ctx) == nil {
			retry, retryDelay = nil, v3RetryMin
			continue
		}
		// The event that announced this version is gone, so do not wait for the poll.
		retry = time.After(retryDelay)
		retryDelay = min(retryDelay+retryDelay, max(v3RetryMin, v.opts.PollInterval))
	}
}

// debounce waits for RefreshDebounce and drops the wakes that arrived by then. It
// returns false once the collection is closed.
func (v *VersionedCollection) debounce(ch <-chan any) bool {
	timer := time.NewTimer(v.opts.RefreshDebounce)
	select {
	case <-v.ctx.Done():
		timer.Stop()
		return false
	case <-timer.C:
	}
	// Drain only events already buffered. A fixed bound prevents a busy publisher
	// from turning this into an unbounded trailing-edge debounce.
	pending := len(ch)
	for range pending {
		<-ch
	}
	select {
	case <-v.wake:
	default:
	}
	return true
}

// WaitForVersion waits for a complete local generation at the given committed
// version or a later commit. Every shard must be installed together before it
// succeeds. Committed-version receipts survive generation pruning.
func (v *VersionedCollection) WaitForVersion(ctx context.Context, version Version) error {
	if !v.valid(version) {
		return ErrInvalidVersion
	}
	sequence, err := v.client.Get(ctx, v.key("committed:"+string(version))).Uint64()
	if err != nil {
		return err
	}
	v.signal()
	t := time.NewTicker(v3WaitPoll)
	defer t.Stop()
	var lost Version
	for {
		if err := v.check(ctx); err != nil {
			return err
		}
		if e := v.current.Load(); e != nil && e.version != lost {
			if e.version == version {
				return nil
			}
			// A higher sequence is a later commit only if Redis still knows it. A failover
			// can drop commits, and the next ones then reuse their numbers.
			if e.sequence > sequence {
				n, err := v.client.Exists(ctx, v.key("committed:"+string(e.version))).Result()
				if err != nil {
					return err
				}
				if n == 1 {
					return nil
				}
				lost = e.version
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-v.ctx.Done():
			return ErrVersionedClosed
		case <-t.C:
		}
	}
}

// Close stops background work and invalidates all owned snapshots.
func (v *VersionedCollection) Close() error {
	if v.closed.Swap(true) {
		return nil
	}
	v.cancel()
	v.wg.Wait()
	v.current.Store(nil)
	v.mu.Lock()
	leases := make([]*v3Lease, 0, len(v.leases))
	for l := range v.leases {
		leases = append(leases, l)
	}
	v.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), v3CleanupTimeout)
	defer cancel()
	for _, l := range leases {
		_ = l.release(ctx)
	}
	_ = v.releaseAbandoned(ctx)
	return v.client.Close()
}

func (v *VersionedCollection) manifest(ctx context.Context, t Version) (*v3Manifest, error) {
	m, err := v.loadManifest(ctx, t)
	return m, err
}
func (v *VersionedCollection) legacyManifest(data []byte, t Version) (*v3Manifest, error) {
	var m v3Manifest
	if json.Unmarshal(data, &m) != nil || m.Version != t || m.Sequence == 0 || m.Count < 0 {
		return nil, ErrVersionedCorrupt
	}
	count := 0
	for _, bucket := range &m.Buckets {
		if bucket.Count < 0 || bucket.Count > m.Count-count {
			return nil, ErrVersionedCorrupt
		}
		count += bucket.Count
	}
	if count != m.Count {
		return nil, ErrVersionedCorrupt
	}
	return &m, nil
}

func versionedOptions(opts *VersionedOptions) (VersionedOptions, error) {
	if opts == nil {
		return VersionedOptions{}, errors.New("acor: VersionedOptions required")
	}
	o := *opts
	if err := v3NormalizeShardOptions(&o); err != nil {
		return VersionedOptions{}, err
	}
	if strings.TrimSpace(o.Redis.Name) == "" {
		return VersionedOptions{}, errors.New("acor: collection name required")
	}
	if o.PollInterval == 0 {
		o.PollInterval = v3PollDefault
	}
	if o.LeaseDuration == 0 {
		o.LeaseDuration = v3LeaseDefault
	}
	if o.LeaseRefresh == 0 {
		o.LeaseRefresh = time.Minute
	}
	if o.RefreshDebounce == 0 {
		o.RefreshDebounce = v3DebounceDefault
	}
	if o.RefreshDebounce < 0 {
		return VersionedOptions{}, errors.New("acor: invalid refresh debounce")
	}
	if o.PollInterval < 0 || o.LeaseRefresh <= 0 || o.LeaseDuration <= o.LeaseRefresh {
		return VersionedOptions{}, errors.New("acor: invalid refresh intervals")
	}
	if o.Preset == PresetNone {
		o.Preset = PresetMemoryEfficient
	}
	if o.Preset < PresetSpeed || o.Preset > PresetMemoryEfficient {
		return VersionedOptions{}, errors.New("acor: invalid preset")
	}
	return o, nil
}
