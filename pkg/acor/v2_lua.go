// SPDX-License-Identifier: Apache-2.0

package acor

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// v2WriteScript commits a planned trie mutation under optimistic locking:
// it rejects the write (returns 0) when another client has already moved the
// version on, and otherwise swaps in the new trie fields and output states.
//
// go-redis resends a script whose reply was lost. Finding newVersion already stored
// means this very write committed, so that is a success and not a conflict.
//
// After RollbackToV1, creating the trie again would hide the V1 keywords, so the script
// writes nothing and returns -1. V1 keywords that were never migrated do not stop a
// write: an instance opened with SchemaV2 ignores them.
//
// Add and remove differ only in whether stale output states must be dropped
// first: add rewrites the states it touched, remove replaces the whole set.
// That is the clearOutputs flag.
//
// Precompiled with redis.NewScript so calls go out as EVALSHA.
var v2WriteScript = redis.NewScript(`
	local trieKey = KEYS[1]
	local outputsKey = KEYS[2]
	local oldVersion = ARGV[1]
	local newVersion = ARGV[2]
	local keywords = ARGV[3]
	local prefixes = ARGV[4]
	local outputsJson = ARGV[5]
	local clearOutputs = ARGV[6] == '1'

	local currentVersion = redis.call('HGET', trieKey, 'version')
	if currentVersion == newVersion then
		return 1
	end
	if currentVersion and currentVersion ~= oldVersion then
		return 0
	end
	if not currentVersion and redis.call('EXISTS', trieKey) == 0 and redis.call('EXISTS', KEYS[3], KEYS[4]) == 2 then
		return -1
	end

	redis.call('HSET', trieKey, 'keywords', keywords, 'prefixes', prefixes, 'version', newVersion)

	-- Decode before the DEL: a cjson error aborts the script without rolling
	-- back the commands already run, so nothing destructive may precede it.
	local outputs = cjson.decode(outputsJson)

	if clearOutputs then
		redis.call('DEL', outputsKey)
	end

	for state, jsonOuts in pairs(outputs) do
		redis.call('HSET', outputsKey, state, jsonOuts)
	end

	return 1
`)

// v2ScriptArgs is the complete argument set for v2WriteScript, built by
// marshalTrieArgs. Keeping the arguments typed here means a missing or mistyped
// one is a compile error rather than a runtime assertion.
type v2ScriptArgs struct {
	TrieKey    string
	OutputsKey string
	// RolledBackKey and V1Key both exist while RollbackToV1 is in effect.
	RolledBackKey string
	V1Key         string
	OldVersion    int64
	NewVersion    int64
	Keywords      string // JSON array of keywords
	Prefixes      string // JSON array of trie prefixes
	Outputs       string // JSON object: state -> JSON array of matched keywords
	// ClearOutputs drops the outputs hash before writing, for removes where a
	// state's output list may have shrunk to nothing.
	ClearOutputs bool
}

// runV2Script evaluates v2WriteScript and returns its reply: 1 when the write
// committed, 0 when the optimistic-lock version check failed, -1 after RollbackToV1.
//
// ClearOutputs goes out as a bool: go-redis encodes it as the "1"/"0" the
// script compares against, so there is no flag string to keep in sync.
func runV2Script(ctx context.Context, client redis.UniversalClient, args *v2ScriptArgs) (int64, error) {
	return v2WriteScript.Run(ctx, client,
		[]string{args.TrieKey, args.OutputsKey, args.RolledBackKey, args.V1Key},
		args.OldVersion, args.NewVersion, args.Keywords,
		args.Prefixes, args.Outputs, args.ClearOutputs).Int64()
}

// v2InitScript creates the empty trie unless the collection already exists. One
// step, because a peer may create the collection and write to it between a check
// and a separate write. V1 keywords still waiting for MigrateV1ToV2 are left as
// they are.
const v2InitScript = `
	if redis.call('EXISTS', KEYS[1], KEYS[2]) == 0 then
		redis.call('HSET', KEYS[1], 'keywords', ARGV[1], 'prefixes', ARGV[2], 'version', ARGV[3])
	end
	return 1
`

// initV2Trie checks first so that opening an existing collection stays a plain read.
func initV2Trie(ctx context.Context, client redis.UniversalClient, name string) error {
	keys := []string{trieKey(name), keywordKey(name)}
	exists, err := client.Exists(ctx, keys...).Result()
	if err != nil {
		return fmt.Errorf("failed to check trie key: %w", err)
	}
	if exists != 0 {
		return nil
	}
	empty := emptyTrieFields()
	if err := client.Eval(ctx, v2InitScript, keys,
		empty[fieldKeywords], empty[fieldPrefixes], empty[fieldVersion]).Err(); err != nil {
		return fmt.Errorf("failed to initialize V2 trie: %w", err)
	}
	return nil
}
