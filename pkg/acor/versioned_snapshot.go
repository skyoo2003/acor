// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	redis "github.com/redis/go-redis/v9"
)

type v3Lease struct {
	owner   *VersionedCollection
	member  string
	set     string
	expired atomic.Bool
	closed  atomic.Bool
	shards  map[uint16]struct{} // Guarded by owner.mu; mirrors share the global deadline.
}

// v3Writers names the lease set of writers, which blocks Prune.
const v3Writers = "writers"

// Redis time is authoritative for leases, retention, and fencing.
const v3Now = `local t=redis.call('TIME'); local now=t[1]*1000+math.floor(t[2]/1000); `

func (v *VersionedCollection) acquire(ctx context.Context, expected Version, writer bool) (*v3Lease, Version, error) {
	if err := v.check(ctx); err != nil {
		return nil, "", err
	}
	set := "leases"
	if writer {
		set = v3Writers
	}
	// go-redis resends a script whose reply was lost. If active changed in between, the
	// first copy already granted a lease that this conflict must take back.
	const script = v3Now + `
 if redis.call('EXISTS',KEYS[1])==1 then return {'maintenance'} end
 local active=redis.call('GET',KEYS[2])
 if ARGV[1]~='' and active~=ARGV[1] then
 redis.call('ZREM',KEYS[3],ARGV[1]..'/'..ARGV[2])
 return {'conflict'}
 end
 local member=active..'/'..ARGV[2]
 redis.call('ZADD',KEYS[3],now+ARGV[3],member)
 return {active,member}`
	keys := []string{v.key(v3Maintenance), v.key("active"), v.key(set)}
	id := v3ID()
	r, err := v.client.Eval(ctx, script, keys, string(expected), id, v.opts.LeaseDuration.Milliseconds()).StringSlice()
	if err != nil {
		v.abandonLease(id, err)
		return nil, "", err
	}
	if len(r) == 1 {
		if r[0] == v3Maintenance {
			return nil, "", ErrMaintenance
		}
		return nil, "", ErrConcurrencyConflict
	}
	l := &v3Lease{owner: v, member: r[1], set: set, shards: make(map[uint16]struct{})}
	v.mu.Lock()
	if v.closed.Load() {
		v.mu.Unlock()
		_ = l.close(ctx)
		return nil, "", ErrVersionedClosed
	}
	v.leases[l] = struct{}{}
	v.mu.Unlock()
	return l, Version(r[0]), nil
}

// abandonLease hands a lease request that failed with err to the refresh loop.
func (v *VersionedCollection) abandonLease(id string, err error) {
	var reply redis.Error
	if errors.As(err, &reply) {
		return // Redis answered, so it granted nothing.
	}
	v.mu.Lock()
	v.abandoned[id] = time.Now()
	v.mu.Unlock()
	v.signalCleanup()
}

func (v *VersionedCollection) signalCleanup() {
	select {
	case v.cleanup <- struct{}{}:
	default:
	}
}

// releaseUnreleased retries the leases that close could not release.
func (v *VersionedCollection) releaseUnreleased(ctx context.Context) error {
	v.mu.Lock()
	leases := v.unreleased
	v.unreleased = nil
	v.mu.Unlock()
	for i, l := range leases {
		if err := l.release(ctx); err != nil {
			v.mu.Lock()
			v.unreleased = append(v.unreleased, leases[i:]...)
			v.mu.Unlock()
			return err
		}
	}
	return nil
}

// releaseAbandoned removes the leases that Redis granted to abandoned requests. A
// member ends in the request ID; the generation before it may be unknown here.
func (v *VersionedCollection) releaseAbandoned(ctx context.Context) error {
	if err := v.releaseUnreleased(ctx); err != nil {
		return err
	}
	v.mu.Lock()
	ids := make([]any, 0, len(v.abandoned))
	for id, sent := range v.abandoned {
		if time.Since(sent) > v.opts.LeaseDuration+v3CleanupTimeout {
			delete(v.abandoned, id) // Expired in Redis too.
			continue
		}
		ids = append(ids, id)
	}
	v.mu.Unlock()
	if len(ids) == 0 {
		return nil
	}
	const script = `
 local ids={}
 for _,id in ipairs(ARGV) do ids[id]=true end
 for _,key in ipairs(KEYS) do
 for _,member in ipairs(redis.call('ZRANGE',key,0,-1)) do
 if ids[string.match(member,'[^/]*$')] then redis.call('ZREM',key,member) end
 end
 end
 return 1`
	if err := v.client.Eval(ctx, script, []string{v.key(v3Writers), v.key("leases")}, ids...).Err(); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, id := range ids {
		delete(v.abandoned, id.(string))
	}
	return nil
}
func (l *v3Lease) check(ctx context.Context) error {
	if l.closed.Load() {
		return ErrVersionedClosed
	}
	if l.expired.Load() {
		return ErrLeaseExpired
	}
	if err := l.owner.check(ctx); err != nil {
		return err
	}
	const script = v3Now + `local e=redis.call('ZSCORE',KEYS[1],ARGV[1]); if not e or tonumber(e)<=now then return 0 end; return 1`
	ok, err := l.owner.client.Eval(ctx, script, []string{l.owner.key(l.set)}, l.member).Int()
	if err != nil {
		return err
	}
	if ok == 0 {
		l.expired.Store(true)
		return ErrLeaseExpired
	}
	return nil
}
func (l *v3Lease) renew(ctx context.Context) {
	if l.expired.Load() {
		return
	}
	const script = v3Now + `local e=redis.call('ZSCORE',KEYS[1],ARGV[1]);
 if not e or tonumber(e)<=now then return 0 end;
 redis.call('ZADD',KEYS[1],now+ARGV[2],ARGV[1]); return 1`
	ok, err := l.owner.client.Eval(ctx, script, []string{l.owner.key(l.set)}, l.member, l.owner.opts.LeaseDuration.Milliseconds()).Int()
	if err == nil && ok == 0 {
		l.expired.Store(true)
	}
	if err == nil && ok == 1 && l.set == v3Writers {
		l.owner.mu.Lock()
		shards := make([]uint16, 0, len(l.shards))
		for shard := range l.shards {
			shards = append(shards, shard)
		}
		l.owner.mu.Unlock()
		for _, shard := range shards {
			_ = l.owner.mirrorWriter(ctx, l, shard)
		}
	}
}

// close releases the lease even when ctx has ended. A lease left in Redis blocks
// Prune until it expires, so the refresh loop retries a release that failed. That
// also lets close return soon after the deadline of ctx when Redis does not answer.
func (l *v3Lease) close(ctx context.Context) error {
	timeout := v3CleanupTimeout
	if ctx.Err() != nil {
		timeout = v3CleanupGrace
	} else if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline)+v3CleanupGrace)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	err := l.release(ctx)
	if err != nil {
		l.owner.mu.Lock()
		l.owner.unreleased = append(l.owner.unreleased, l)
		l.owner.mu.Unlock()
		l.owner.signalCleanup()
	}
	return err
}
func (l *v3Lease) release(ctx context.Context) error {
	l.closed.Store(true)
	l.expired.Store(true)
	l.owner.mu.Lock()
	delete(l.owner.leases, l)
	shards := make([]uint16, 0, len(l.shards))
	for shard := range l.shards {
		shards = append(shards, shard)
	}
	l.owner.mu.Unlock()
	err := l.owner.client.ZRem(ctx, l.owner.key(l.set), l.member).Err()
	for _, shard := range shards {
		err = errors.Join(err, l.owner.client.ZRem(ctx, l.owner.shardKey(shard, v3Writers), l.member).Err())
	}
	return err
}
func (v *VersionedCollection) renewLoop() {
	defer v.wg.Done()
	t := time.NewTicker(v.opts.LeaseRefresh)
	defer t.Stop()
	for {
		select {
		case <-v.ctx.Done():
			return
		case <-t.C:
			v.mu.Lock()
			ls := make([]*v3Lease, 0, len(v.leases))
			for l := range v.leases {
				ls = append(ls, l)
			}
			v.mu.Unlock()
			for _, l := range ls {
				l.renew(v.ctx)
			}
		}
	}
}

// Snapshot is a leased, immutable dictionary view. Close it after use. Its
// cursors are bound to its version and must not be interpreted by callers.
type Snapshot struct {
	owner    *VersionedCollection
	manifest *v3Manifest
	lease    *v3Lease
}

// Snapshot pins the active generation before reading its manifest.
func (v *VersionedCollection) Snapshot(ctx context.Context) (*Snapshot, error) {
	l, t, err := v.acquire(ctx, "", false)
	if err != nil {
		return nil, err
	}
	m, err := v.manifest(ctx, t)
	if err != nil {
		_ = l.close(ctx)
		return nil, err
	}
	return &Snapshot{owner: v, manifest: m, lease: l}, nil
}

// Version returns the pinned opaque token.
func (s *Snapshot) Version() Version { return s.manifest.Version }

// Count returns the pinned keyword count without I/O.
func (s *Snapshot) Count() int { return s.manifest.Count }

// Close releases the generation lease, even if ctx has already ended. Subsequent
// reads fail.
func (s *Snapshot) Close(ctx context.Context) error { return s.lease.close(ctx) }

// DictionaryPage lists keywords in bucket number, then lexical order. An empty
// NextCursor marks the end; an empty input cursor starts the snapshot.
type DictionaryPage struct {
	Keywords   []string
	NextCursor string
	Version    Version
}

type v3Cursor struct {
	Version Version
	Bucket  int
	Offset  int
}

// List reads at most limit entries; limit must be positive. It does not load the
// entire dictionary. A large individual keyword can exceed the chunk target.
func (s *Snapshot) List(ctx context.Context, cursor string, limit int) (*DictionaryPage, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("acor: page limit must be positive")
	}
	if err := s.lease.check(ctx); err != nil {
		return nil, err
	}
	c, err := s.cursor(cursor)
	if err != nil {
		return nil, err
	}
	p := &DictionaryPage{Version: s.Version(), Keywords: make([]string, 0, min(limit, v3PageHint))}
	for c.Bucket < v3BucketCount {
		words, err := s.owner.bucket(ctx, s.manifest.Buckets[c.Bucket])
		if err != nil {
			return nil, err
		}
		if c.Offset > len(words) {
			return nil, ErrInvalidVersion
		}
		n := min(limit-len(p.Keywords), len(words)-c.Offset)
		p.Keywords = append(p.Keywords, words[c.Offset:c.Offset+n]...)
		c.Offset += n
		if c.Offset == len(words) {
			c.Bucket++
			c.Offset = 0
		}
		if len(p.Keywords) == limit {
			break
		}
	}
	// Skip empty buckets so the final nonempty page has no continuation.
	for c.Bucket < v3BucketCount && s.manifest.Buckets[c.Bucket].Count == 0 {
		c.Bucket++
	}
	if c.Bucket < v3BucketCount {
		b, _ := json.Marshal(c)
		p.NextCursor = base64.RawURLEncoding.EncodeToString(b)
	}
	if err := s.lease.check(ctx); err != nil {
		return nil, err
	}
	return p, nil
}
func (v *VersionedCollection) bucket(ctx context.Context, b v3Bucket) ([]string, error) {
	var words []string
	_, err := v.readBuckets(ctx, []v3Bucket{b}, []int{0}, func(_ int, w []string) { words = w })
	return words, err
}

const (
	// One read deadline covers every reply of a pipeline, so a batch is bounded by
	// bytes as well as by commands. Chunk sizes are not in the manifest: the first
	// batch stays small enough to fit even at the chunk target, and each later one
	// is sized by the largest chunk of the batch before it.
	v3ReadBytes      = 4 * v3ChunkBytes
	v3ReadBatchFirst = v3ReadBytes / v3ChunkBytes
	v3ReadBatch      = 512
)

// readBuckets passes the verified words of each numbered bucket to visit, in the
// order given, reading many chunks per round trip. On failure it also returns the
// number of the bucket that failed. A bucket's chunks are never split across
// batches, so one with many chunks can exceed the limits on its own.
func (v *VersionedCollection) readBuckets(ctx context.Context, buckets []v3Bucket, numbers []int,
	visit func(number int, words []string)) (failed int, err error) {
	limit := v3ReadBatchFirst
	for len(numbers) > 0 {
		if err := ctx.Err(); err != nil {
			return numbers[0], err
		}
		n, chunks := 0, 0
		for n < len(numbers) && (n == 0 || chunks+len(buckets[numbers[n]].Chunks) <= limit) {
			chunks += len(buckets[numbers[n]].Chunks)
			n++
		}
		cmds := make([]*redis.StringCmd, 0, chunks)
		_, err := v.client.Pipelined(ctx, func(pipe redis.Pipeliner) error {
			for _, number := range numbers[:n] {
				for _, hash := range buckets[number].Chunks {
					cmds = append(cmds, pipe.Get(ctx, v.bucketChunkKey(buckets[number], hash)))
				}
			}
			return nil
		})
		// A failed command is reported below with its bucket; this is a pipeline
		// that failed without marking any.
		if err != nil && !slices.ContainsFunc(cmds, func(cmd *redis.StringCmd) bool { return cmd.Err() != nil }) {
			return numbers[0], err
		}
		largest := 1
		for _, cmd := range cmds {
			largest = max(largest, len(cmd.Val()))
		}
		limit = min(max(v3ReadBytes/largest, 1), v3ReadBatch)
		for _, number := range numbers[:n] {
			count := len(buckets[number].Chunks)
			words, err := v3DecodeBucket(buckets[number], cmds[:count])
			if err != nil {
				return number, err
			}
			visit(number, words)
			cmds = cmds[count:]
		}
		numbers = numbers[n:]
	}
	return 0, nil
}

// v3DecodeBucket verifies the replies for b's chunks and joins their words.
func v3DecodeBucket(b v3Bucket, chunks []*redis.StringCmd) ([]string, error) {
	words := make([]string, 0, b.Count)
	if b.Count == 0 {
		if len(b.Chunks) != 0 {
			return nil, ErrVersionedCorrupt
		}
		return words, nil
	}
	for i, h := range b.Chunks {
		data, err := chunks[i].Bytes()
		if err != nil {
			if b.sharded && errors.Is(err, redis.Nil) {
				return nil, ErrVersionedCorrupt
			}
			return nil, err
		}
		if v3Hash(data) != h {
			return nil, ErrVersionedCorrupt
		}
		var part []string
		if json.Unmarshal(data, &part) != nil {
			return nil, ErrVersionedCorrupt
		}
		words = append(words, part...)
	}
	if len(words) != b.Count || !slices.IsSorted(words) {
		return nil, ErrVersionedCorrupt
	}
	// The only chunk of a bucket holds the bytes the bucket checksum covers, and
	// they were just verified. Several chunks have to be joined to check it.
	if len(b.Chunks) == 1 && b.Chunks[0] == b.Checksum {
		return words, nil
	}
	if data, _ := json.Marshal(words); v3Hash(data) != b.Checksum {
		return nil, ErrVersionedCorrupt
	}
	return words, nil
}

func v3AllBuckets() []int {
	numbers := make([]int, v3BucketCount)
	for i := range numbers {
		numbers[i] = i
	}
	return numbers
}

func (v *VersionedCollection) bucketChunkKey(b v3Bucket, hash string) string {
	if b.sharded {
		return v.shardKey(b.shard, "chunk:"+hash)
	}
	return v.key("chunk:" + hash)
}

func (s *Snapshot) all(ctx context.Context) ([]string, error) {
	if err := s.lease.check(ctx); err != nil {
		return nil, err
	}
	words := make([]string, 0, s.Count())
	if _, err := s.owner.readBuckets(ctx, s.manifest.Buckets[:], v3AllBuckets(), func(_ int, w []string) {
		words = append(words, w...)
	}); err != nil {
		return nil, err
	}
	if err := s.lease.check(ctx); err != nil {
		return nil, err
	}
	return words, nil
}

// DictionaryDiff compares a target with a pinned snapshot without writing.
// Each slice is sorted lexically after normalization and deduplication.
type DictionaryDiff struct {
	Added    []string
	Removed  []string
	Retained []string
	Version  Version
}

// Diff reports additions, removals and retained keywords for a full replacement.
func (s *Snapshot) Diff(ctx context.Context, target []string) (*DictionaryDiff, error) {
	normalized, err := v3Normalize(target, s.owner.opts.CaseSensitive)
	if err != nil {
		return nil, err
	}
	words, err := s.all(ctx)
	if err != nil {
		return nil, err
	}
	old := make(map[string]struct{}, len(words))
	for _, w := range words {
		old[w] = struct{}{}
	}
	d := &DictionaryDiff{Version: s.Version(), Added: []string{}, Removed: []string{}, Retained: []string{}}
	for _, w := range normalized {
		if _, ok := old[w]; ok {
			d.Retained = append(d.Retained, w)
			delete(old, w)
		} else {
			d.Added = append(d.Added, w)
		}
	}
	for w := range old {
		d.Removed = append(d.Removed, w)
	}
	slices.Sort(d.Removed)
	return d, nil
}
func v3Normalize(words []string, sensitive bool) ([]string, error) {
	out := make([]string, 0, len(words))
	for _, w := range words {
		if !utf8.ValidString(w) {
			return nil, fmt.Errorf("acor: keyword is not valid UTF-8")
		}
		w = strings.TrimSpace(w)
		if !sensitive {
			w = strings.ToLower(w)
		}
		if w == "" {
			return nil, ErrEmptyKeyword
		}
		out = append(out, w)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
func v3BucketNumber(w string) int {
	h := v3Hash([]byte(w))
	n, _ := strconv.ParseUint(h[:3], 16, 12)
	return int(n)
}

func (s *Snapshot) cursor(cursor string) (v3Cursor, error) {
	c := v3Cursor{Version: s.Version()}
	if cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(b, &c) != nil || c.Version != s.Version() || c.Bucket < 0 || c.Bucket >= v3BucketCount || c.Offset < 0 {
			return c, ErrInvalidVersion
		}
	}
	return c, nil
}
