// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
)

func TestMigrateV1ToV2(t *testing.T) {
	s := miniredis.RunT(t)
	client := newTestRedisClient(s.Addr())
	defer func() { _ = client.Close() }()

	ctx := context.Background()
	client.SAdd(ctx, "{test}:keyword", "he", "she", "his")
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 0, Member: ""})
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 1, Member: "h"})
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 1, Member: "he"})
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 1, Member: "s"})
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 1, Member: "sh"})
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 1, Member: "she"})
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 1, Member: "hi"})
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 1, Member: "his"})

	client.SAdd(ctx, "{test}:output:he", "he")
	client.SAdd(ctx, "{test}:output:she", "he", "she")
	client.SAdd(ctx, "{test}:output:his", "his")

	client.SAdd(ctx, "{test}:node:he", "h", "he")
	client.SAdd(ctx, "{test}:node:she", "s", "sh", "she")
	client.SAdd(ctx, "{test}:node:his", "h", "hi", "his")

	ac := &AhoCorasick{
		redisClient: client,
		ctx:         ctx,
		name:        "test",
	}

	result, err := ac.MigrateV1ToV2(&MigrationOptions{DryRun: true})
	if err != nil {
		t.Fatalf("MigrateV1ToV2(dry-run) error: %v", err)
	}

	if !result.DryRun {
		t.Error("DryRun should be true in result")
	}

	if client.Exists(ctx, "{test}:prefix").Val() == 0 {
		t.Error("V1 prefix key should still exist after dry-run")
	}

	result, err = ac.MigrateV1ToV2(&MigrationOptions{KeepOldKeys: false})
	if err != nil {
		t.Fatalf("MigrateV1ToV2() error: %v", err)
	}

	if result.Status != migrationStatusSuccess {
		t.Errorf("Status = %s, want success", result.Status)
	}
	if result.FromSchema != SchemaV1 {
		t.Errorf("FromSchema = %d, want %d", result.FromSchema, SchemaV1)
	}
	if result.ToSchema != SchemaV2 {
		t.Errorf("ToSchema = %d, want %d", result.ToSchema, SchemaV2)
	}
	if result.Keywords != 3 {
		t.Errorf("Keywords = %d, want 3", result.Keywords)
	}

	if client.Exists(ctx, "{test}:trie").Val() == 0 {
		t.Error("V2 trie key should exist after migration")
	}

	if client.Exists(ctx, "{test}:prefix").Val() != 0 {
		t.Error("V1 prefix key should be deleted after migration")
	}

	trieData := client.HGetAll(ctx, "{test}:trie").Val()
	var keywords []string
	_ = json.Unmarshal([]byte(trieData["keywords"]), &keywords)
	if len(keywords) != 3 {
		t.Errorf("Migrated keywords count = %d, want 3", len(keywords))
	}
}

func TestMigrateAlreadyV2(t *testing.T) {
	s := miniredis.RunT(t)
	client := newTestRedisClient(s.Addr())
	defer func() { _ = client.Close() }()

	client.HSet(context.Background(), "{test}:trie", "version", "123")

	ac := &AhoCorasick{
		redisClient: client,
		ctx:         context.Background(),
		name:        "test",
	}

	_, err := ac.MigrateV1ToV2(nil)
	if err == nil {
		t.Error("MigrateV1ToV2 should return error for already V2")
	}
}

func TestMigrateNoData(t *testing.T) {
	s := miniredis.RunT(t)
	client := newTestRedisClient(s.Addr())
	defer func() { _ = client.Close() }()

	ac := &AhoCorasick{
		redisClient: client,
		ctx:         context.Background(),
		name:        "test",
	}

	_, err := ac.MigrateV1ToV2(nil)
	if err == nil {
		t.Error("MigrateV1ToV2 should return error when no V1 data exists")
	}
}

func TestMigrationProgress(t *testing.T) {
	s := miniredis.RunT(t)
	client := newTestRedisClient(s.Addr())
	defer func() { _ = client.Close() }()

	ctx := context.Background()
	client.SAdd(ctx, "{test}:keyword", "he")
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 0, Member: ""})
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 1, Member: "h"})
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 1, Member: "he"})
	client.SAdd(ctx, "{test}:output:he", "he")
	client.SAdd(ctx, "{test}:node:he", "h", "he")

	ac := &AhoCorasick{
		redisClient: client,
		ctx:         ctx,
		name:        "test",
	}

	var progressCalls []string
	opts := &MigrationOptions{
		DryRun: true,
		Progress: func(step, total int, message string) {
			progressCalls = append(progressCalls, message)
		},
	}

	_, err := ac.MigrateV1ToV2(opts)
	if err != nil {
		t.Fatalf("MigrateV1ToV2 error: %v", err)
	}

	if len(progressCalls) < 3 {
		t.Errorf("Expected at least 3 progress calls, got %d", len(progressCalls))
	}
}

func TestRollbackToV1(t *testing.T) {
	s := miniredis.RunT(t)
	client := newTestRedisClient(s.Addr())
	defer func() { _ = client.Close() }()

	ctx := context.Background()
	client.SAdd(ctx, "{test}:keyword", "he")
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 0, Member: ""})
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 1, Member: "h"})
	client.ZAdd(ctx, "{test}:prefix", redis.Z{Score: 1, Member: "he"})
	client.ZAdd(ctx, "{test}:suffix", redis.Z{Score: 0, Member: ""})
	client.ZAdd(ctx, "{test}:suffix", redis.Z{Score: 1, Member: "eh"})
	client.ZAdd(ctx, "{test}:suffix", redis.Z{Score: 1, Member: "h"})

	ac := &AhoCorasick{
		redisClient: client,
		ctx:         ctx,
		name:        "test",
	}

	_, err := ac.MigrateV1ToV2(&MigrationOptions{KeepOldKeys: true})
	if err != nil {
		t.Fatalf("MigrateV1ToV2 error: %v", err)
	}

	if client.Exists(ctx, "{test}:trie").Val() == 0 {
		t.Error("V2 trie key should exist after migration")
	}

	err = ac.RollbackToV1()
	if err != nil {
		t.Fatalf("RollbackToV1 error: %v", err)
	}

	if client.Exists(ctx, "{test}:trie").Val() != 0 {
		t.Error("V2 trie key should be deleted after rollback")
	}

	if ac.schemaVersion != SchemaV1 {
		t.Errorf("schemaVersion = %d, want %d", ac.schemaVersion, SchemaV1)
	}
}

func TestRollbackToV1NoV1Keys(t *testing.T) {
	s := miniredis.RunT(t)
	client := newTestRedisClient(s.Addr())
	defer func() { _ = client.Close() }()

	ctx := context.Background()
	client.HSet(ctx, "{test}:trie", "version", "123")

	ac := &AhoCorasick{
		redisClient: client,
		ctx:         ctx,
		name:        "test",
	}

	err := ac.RollbackToV1()
	if err == nil {
		t.Error("RollbackToV1 should return error when V1 keys don't exist")
	}
}

func openV1Migration(t *testing.T, server *miniredis.Miniredis) *AhoCorasick {
	t.Helper()
	ac, err := Create(&AhoCorasickArgs{Addr: server.Addr(), Name: "stalled", SchemaVersion: SchemaV1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ac.Close() })
	return ac
}

// stallAtWrite runs fn after the V1 data was read and before V2 is written, once
// the migration lock has expired.
func stallAtWrite(server *miniredis.Miniredis, fn func()) *MigrationOptions {
	return &MigrationOptions{Progress: func(done, total int, _ string) {
		if done == total {
			server.FastForward(migrationLockTTL + time.Second)
			fn()
		}
	}}
}

func TestStalledMigrationKeepsNewerV2Writes(t *testing.T) {
	server := miniredis.RunT(t)
	if _, err := v1Writable(t, openV1Migration(t, server)).Add("he"); err != nil {
		t.Fatal(err)
	}
	stalled, other := openV1Migration(t, server), openV1Migration(t, server)

	_, err := stalled.MigrateV1ToV2(stallAtWrite(server, func() {
		if _, otherErr := other.MigrateV1ToV2(nil); otherErr != nil {
			t.Errorf("second migration: %v", otherErr)
		}
		if _, otherErr := other.Add("she"); otherErr != nil {
			t.Errorf("Add after migration: %v", otherErr)
		}
	}))
	if !errors.Is(err, ErrAlreadyV2) {
		t.Errorf("stalled migration error = %v, want ErrAlreadyV2", err)
	}
	matches, err := other.Find("she")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(matches)
	if !slices.Equal(matches, []string{"he", "she"}) {
		t.Errorf("Find after stalled migration = %v, want [he she]", matches)
	}
}

func TestStalledMigrationKeepsAnotherOwnersLock(t *testing.T) {
	server := miniredis.RunT(t)
	if _, err := v1Writable(t, openV1Migration(t, server)).Add("he"); err != nil {
		t.Fatal(err)
	}
	stalled := openV1Migration(t, server)

	_, err := stalled.MigrateV1ToV2(stallAtWrite(server, func() {
		if setErr := server.Set("{stalled}:migration_lock", "another owner"); setErr != nil {
			t.Error(setErr)
		}
	}))
	if !errors.Is(err, ErrMigrationInProg) {
		t.Errorf("stalled migration error = %v, want ErrMigrationInProg", err)
	}
	if _, err = openV1Migration(t, server).MigrateV1ToV2(nil); !errors.Is(err, ErrMigrationInProg) {
		t.Errorf("migration while another owner holds the lock = %v, want ErrMigrationInProg", err)
	}
	matches, err := openV1Migration(t, server).Find("he")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(matches, []string{"he"}) {
		t.Errorf("V1 Find = %v, want [he]", matches)
	}
}

// Opening V1 data as V2 must neither hide it from a migration nor write to it.
func TestMigrateV1DataOpenedAsV2(t *testing.T) {
	for name, placeholder := range map[string]bool{"untouched": false, "empty V2 trie left by an older release": true} {
		t.Run(name, func(t *testing.T) {
			server := miniredis.RunT(t)
			if _, err := v1Writable(t, openV1Migration(t, server)).Add("he"); err != nil {
				t.Fatal(err)
			}
			if placeholder {
				server.HSet("{stalled}:trie", "version", "1", "keywords", "[]", "prefixes", `[""]`)
			}
			before := server.Dump()
			ac, err := Create(&AhoCorasickArgs{Addr: server.Addr(), Name: "stalled", SchemaVersion: SchemaV2, EnableCache: true})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ac.Close() }()
			if matches, findErr := ac.Find("he"); findErr != nil || len(matches) != 0 {
				t.Fatalf("V2 Find before migration = %v, %v, want none", matches, findErr)
			}
			result, err := ac.MigrateV1ToV2(&MigrationOptions{DryRun: true})
			if err != nil || result.Keywords != 1 {
				t.Fatalf("dry run = %+v, %v, want 1 keyword", result, err)
			}
			if after := server.Dump(); after != before {
				t.Errorf("opening and previewing changed Redis:\n%s\nwant:\n%s", after, before)
			}
			if _, err = ac.MigrateV1ToV2(nil); err != nil {
				t.Fatalf("migration: %v", err)
			}
			if matches, findErr := ac.Find("he"); findErr != nil || !slices.Equal(matches, []string{"he"}) {
				t.Errorf("Find after migration = %v, %v, want [he]", matches, findErr)
			}
			if _, err = ac.MigrateV1ToV2(nil); !errors.Is(err, ErrAlreadyV2) {
				t.Errorf("second migration = %v, want ErrAlreadyV2", err)
			}
		})
	}
}

func TestMigrateKeepsExistingV2Keywords(t *testing.T) {
	server := miniredis.RunT(t)
	if _, err := v1Writable(t, openV1Migration(t, server)).Add("he"); err != nil {
		t.Fatal(err)
	}
	ac, err := Create(&AhoCorasickArgs{Addr: server.Addr(), Name: "stalled", SchemaVersion: SchemaV2})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ac.Close() }()
	if _, err = ac.Add("she"); err != nil {
		t.Fatal(err)
	}
	before := server.Dump()
	if _, err = ac.MigrateV1ToV2(nil); !errors.Is(err, ErrAlreadyV2) {
		t.Errorf("migration over V2 keywords = %v, want ErrAlreadyV2", err)
	}
	if after := server.Dump(); after != before {
		t.Errorf("refused migration changed Redis:\n%s\nwant:\n%s", after, before)
	}
}

func TestMigrationReadsInBatches(t *testing.T) {
	server := miniredis.RunT(t)
	fixture := v1Writable(t, openV1Migration(t, server))
	for i := range 100 {
		if _, err := fixture.Add(fmt.Sprintf("word%02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	ac := openV1Migration(t, server)
	trips := 0
	ac.redisClient.AddHook(countingHook{&trips})
	result, err := ac.MigrateV1ToV2(nil)
	if err != nil || result.Keywords != 100 {
		t.Fatalf("migration = %+v, %v", result, err)
	}
	if trips > 25 {
		t.Errorf("migration took %d round trips; reads must not grow with the dictionary", trips)
	}
	if got, err := ac.Find("xword42x"); err != nil || !slices.Equal(got, []string{"word42"}) {
		t.Errorf("Find after migration = %v, %v, want [word42]", got, err)
	}
}
