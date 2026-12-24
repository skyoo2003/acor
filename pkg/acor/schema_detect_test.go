// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	miniredis "github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
)

// v1Server returns a server holding the V1 collection "stalled" with one keyword, he.
func v1Server(t *testing.T) *miniredis.Miniredis {
	t.Helper()
	server := miniredis.RunT(t)
	if _, err := v1Writable(t, openV1Migration(t, server)).Add("he"); err != nil {
		t.Fatal(err)
	}
	return server
}

// openStalled opens "stalled" with args, which need no address or name.
func openStalled(t *testing.T, server *miniredis.Miniredis, args *AhoCorasickArgs) *AhoCorasick {
	t.Helper()
	args.Addr, args.Name = server.Addr(), "stalled"
	ac, err := Create(args)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ac.Close() })
	return ac
}

func assertFinds(t *testing.T, ac *AhoCorasick, text string, want ...string) {
	t.Helper()
	got, err := ac.Find(text)
	slices.Sort(got)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Find(%q) = %v, %v, want %v", text, got, err, want)
	}
}

func TestDefaultSchemaReadsUnmigratedV1(t *testing.T) {
	server := v1Server(t)
	before := server.Dump()

	ac := openStalled(t, server, &AhoCorasickArgs{})
	if got := ac.SchemaVersion(); got != SchemaV1 {
		t.Errorf("SchemaVersion() = %d, want %d", got, SchemaV1)
	}
	assertFinds(t, ac, "he", "he")
	if _, err := ac.Add("she"); !errors.Is(err, ErrV1ReadOnly) {
		t.Errorf("Add = %v, want ErrV1ReadOnly", err)
	}
	if _, err := ac.Remove("he"); !errors.Is(err, ErrV1ReadOnly) {
		t.Errorf("Remove = %v, want ErrV1ReadOnly", err)
	}
	if after := server.Dump(); after != before {
		t.Errorf("reading changed Redis:\n%s\nwant:\n%s", after, before)
	}

	if _, err := ac.MigrateV1ToV2(nil); err != nil {
		t.Fatalf("migration after a refused Add: %v", err)
	}
	if _, err := ac.Add("she"); err != nil {
		t.Errorf("Add after migration: %v", err)
	}
	assertFinds(t, openStalled(t, server, &AhoCorasickArgs{}), "she", "he", "she")
}

func TestDefaultSchemaReadsV1AfterRollback(t *testing.T) {
	server := v1Server(t)
	ac := openStalled(t, server, &AhoCorasickArgs{})
	if _, err := ac.MigrateV1ToV2(&MigrationOptions{KeepOldKeys: true}); err != nil {
		t.Fatal(err)
	}
	if err := ac.RollbackToV1(); err != nil {
		t.Fatal(err)
	}
	assertFinds(t, openStalled(t, server, &AhoCorasickArgs{}), "he", "he")
}

func TestDefaultSchemaFlushesUnmigratedV1(t *testing.T) {
	server := v1Server(t)
	if err := openStalled(t, server, &AhoCorasickArgs{}).Flush(); err != nil {
		t.Fatal(err)
	}
	if keys := server.Keys(); len(keys) != 0 {
		t.Errorf("keys after flush = %v, want none", keys)
	}
	ac := openStalled(t, server, &AhoCorasickArgs{})
	if got := ac.SchemaVersion(); got != SchemaV2 {
		t.Errorf("SchemaVersion() after flush = %d, want %d", got, SchemaV2)
	}
}

// Kept V1 keys must stay hidden once the V2 collection has been emptied.
func TestDefaultSchemaKeepsEmptiedV2(t *testing.T) {
	for name, empty := range map[string]func(*AhoCorasick) error{
		"flush":               (*AhoCorasick).Flush,
		"last keyword remove": func(ac *AhoCorasick) error { _, err := ac.Remove("he"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			server := v1Server(t)
			ac := openStalled(t, server, &AhoCorasickArgs{})
			if _, err := ac.MigrateV1ToV2(&MigrationOptions{KeepOldKeys: true}); err != nil {
				t.Fatal(err)
			}
			if err := empty(ac); err != nil {
				t.Fatal(err)
			}
			reopened := openStalled(t, server, &AhoCorasickArgs{})
			if got := reopened.SchemaVersion(); got != SchemaV2 {
				t.Errorf("SchemaVersion() = %d, want %d", got, SchemaV2)
			}
			assertFinds(t, reopened, "he")
		})
	}
}

func TestV1RefusesCacheAndPresetWhenDetected(t *testing.T) {
	server := v1Server(t)
	before := server.Dump()
	for name, tc := range map[string]struct {
		args AhoCorasickArgs
		want error
	}{
		"cache":  {AhoCorasickArgs{EnableCache: true}, ErrCacheRequiresV2},
		"preset": {AhoCorasickArgs{Preset: PresetBalanced}, ErrPresetRequiresV2},
	} {
		t.Run(name, func(t *testing.T) {
			tc.args.Addr, tc.args.Name = server.Addr(), "stalled"
			ac, err := Create(&tc.args)
			if !errors.Is(err, tc.want) {
				t.Errorf("Create = %v, want %v", err, tc.want)
			}
			if ac != nil {
				_ = ac.Close()
				t.Error("expected no instance when construction fails")
			}
		})
	}
	if after := server.Dump(); after != before {
		t.Errorf("refused opens changed Redis:\n%s\nwant:\n%s", after, before)
	}
}

func TestExplicitV2IgnoresV1Keys(t *testing.T) {
	for name, args := range map[string]AhoCorasickArgs{
		"plain":  {SchemaVersion: SchemaV2},
		"cache":  {SchemaVersion: SchemaV2, EnableCache: true},
		"preset": {SchemaVersion: SchemaV2, Preset: PresetBalanced},
	} {
		t.Run(name, func(t *testing.T) {
			ac := openStalled(t, v1Server(t), &args)
			if got := ac.SchemaVersion(); got != SchemaV2 {
				t.Errorf("SchemaVersion() = %d, want %d", got, SchemaV2)
			}
			assertFinds(t, ac, "he")
			if _, err := ac.Add("she"); err != nil {
				t.Errorf("Add: %v", err)
			}
		})
	}
}

// An instance that chose V1 by itself must not answer from V1 keys that another
// process has migrated away, or has kept while V2 moves on.
func TestDetectedV1RefusesAfterMigrationElsewhere(t *testing.T) {
	for name, keep := range map[string]bool{"old keys deleted": false, "old keys kept": true} {
		t.Run(name, func(t *testing.T) {
			server := v1Server(t)
			ac := openStalled(t, server, &AhoCorasickArgs{})
			other := openStalled(t, server, &AhoCorasickArgs{})
			if _, err := other.MigrateV1ToV2(&MigrationOptions{KeepOldKeys: keep}); err != nil {
				t.Fatal(err)
			}
			for op, call := range map[string]func() error{
				"Find":     func() error { _, err := ac.Find("he"); return err },
				"Contains": func() error { _, err := ac.Contains("he"); return err },
				"Suggest":  func() error { _, err := ac.Suggest("h"); return err },
				"Info":     func() error { _, err := ac.Info(); return err },
				"Flush":    ac.Flush,
			} {
				if err := call(); !errors.Is(err, ErrAlreadyV2) {
					t.Errorf("%s = %v, want ErrAlreadyV2", op, err)
				}
			}
			assertFinds(t, other, "he", "he")
		})
	}
}

type countingHook struct{ trips *int }

func (h countingHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h countingHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error { *h.trips++; return next(ctx, cmd) }
}
func (h countingHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error { *h.trips++; return next(ctx, cmds) }
}

func TestRTTDetectSchema(t *testing.T) {
	ac, mr := createAhoCorasick(t)
	defer mr.Close()
	defer ac.Close()

	trips := 0
	client := newTestRedisClient(mr.Addr())
	defer func() { _ = client.Close() }()
	client.AddHook(countingHook{&trips})
	if _, _, err := detectSchema(context.Background(), client, "test"); err != nil {
		t.Fatal(err)
	}
	trips = 0 // the first call also paid for the connection handshake
	schema, empty, err := detectSchema(context.Background(), client, "test")
	if err != nil || schema != SchemaV2 || empty {
		t.Fatalf("detectSchema = %d, %v, %v, want an existing V2 collection", schema, empty, err)
	}
	// Opening V2 cost one EXISTS before detection, so detection may cost only one.
	if trips != 1 {
		t.Errorf("detectSchema = %d round trips, want 1", trips)
	}
}

func TestAlreadyV2ReportsLeftoverV1Keywords(t *testing.T) {
	server := v1Server(t)
	ac := openStalled(t, server, &AhoCorasickArgs{SchemaVersion: SchemaV2})
	if _, err := ac.Add("she"); err != nil {
		t.Fatal(err)
	}
	_, err := ac.MigrateV1ToV2(nil)
	if !errors.Is(err, ErrAlreadyV2) || !strings.Contains(err.Error(), "1 keyword") {
		t.Errorf("migration = %v, want ErrAlreadyV2 naming 1 leftover V1 keyword", err)
	}
}
