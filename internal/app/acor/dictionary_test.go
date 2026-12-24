// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"

	"github.com/skyoo2003/acor/pkg/acor"
)

func TestDictionaryCLI(t *testing.T) {
	server := miniredis.RunT(t)
	invoke := func(input string, args ...string) []byte {
		t.Helper()
		all := append([]string{"-addr", server.Addr(), "-name", "cli-v3", "dictionary"}, args...)
		var out, stderr bytes.Buffer
		if code := runWithInput(all, strings.NewReader(input), &out, &stderr, createService); code != 0 {
			t.Fatalf("code=%d err=%s", code, stderr.String())
		}
		return out.Bytes()
	}
	var status acor.VersionedStatus
	if err := json.Unmarshal(invoke("", "status"), &status); err != nil {
		t.Fatal(err)
	}
	var written acor.WriteResult
	if err := json.Unmarshal(invoke(`["hello","한국"]`, "replace", "--expected-version", string(status.ServingVersion)), &written); err != nil {
		t.Fatal(err)
	}
	var page acor.DictionaryPage
	if err := json.Unmarshal(invoke("", "list", "--limit", "1"), &page); err != nil || len(page.Keywords) != 1 || page.NextCursor == "" {
		t.Fatal(page, err)
	}
	invoke("", "list", "--cursor", page.NextCursor)
	invoke(`["hello"]`, "diff")
	invoke("", "prune")
	invoke(`[]`, "replace", "--allow-empty", "--expected-version", string(written.Version))
}

// runDict runs a dictionary command against server, with global flags placed first.
func runDict(server *miniredis.Miniredis, input string, global []string, args ...string) (code int, stdout, stderr string) {
	all := append([]string{"-addr", server.Addr(), "-name", "cli-v3"}, global...)
	all = append(append(all, "dictionary"), args...)
	var out, errOut bytes.Buffer
	code = runWithInput(all, strings.NewReader(input), &out, &errOut, createService)
	return code, out.String(), errOut.String()
}

func TestDictionaryFind(t *testing.T) {
	server := miniredis.RunT(t)
	_, out, _ := runDict(server, "", nil, "status")
	var status acor.VersionedStatus
	if err := json.Unmarshal([]byte(out), &status); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runDict(server, `["he","she"]`, nil, "replace", "--expected-version", string(status.ActiveVersion)); code != 0 {
		t.Fatal(stderr)
	}
	const found = `{"matches":[{"keyword":"she","start":1,"end":4},{"keyword":"he","start":2,"end":4}]}` + "\n"
	for name, tc := range map[string]struct{ input, arg, want string }{
		"argument": {"", "ushers", found},
		"stdin":    {"ushers", "-", found},
		"no match": {"", "zzz", `{"matches":[]}` + "\n"},
	} {
		if code, stdout, stderr := runDict(server, tc.input, nil, "find", tc.arg); code != 0 || stdout != tc.want {
			t.Errorf("%s: exit code %d, stdout %q, stderr %q, want %q", name, code, stdout, stderr, tc.want)
		}
	}
}

func TestDictionaryFailurePrintsNoResult(t *testing.T) {
	server := miniredis.RunT(t)
	for _, args := range [][]string{
		{"replace", "--expected-version", "stale"},
		{"copy-v2", "--source", "missing", "--expected-version", "stale"},
		{"list", "--cursor", "junk"},
	} {
		if code, stdout, stderr := runDict(server, `["x"]`, nil, args...); code != 1 || stdout != "" || stderr == "" {
			t.Errorf("%v: exit code %d, stdout %q, stderr %q, want 1 and only an error", args, code, stdout, stderr)
		}
	}
}

func TestDictionaryKeepsPartialResultWithError(t *testing.T) {
	want := &acor.WriteResult{OperationID: "op"}
	if got, err := optional(want, acor.ErrConcurrencyConflict); got != any(want) || err == nil {
		t.Errorf("optional = %v, %v, want the result and its error", got, err)
	}
}

func TestDictionaryRejectsFlagsThatDoNotApply(t *testing.T) {
	server := miniredis.RunT(t)
	for _, global := range [][]string{
		{"-dry-run"}, {"-keep-old-keys"}, {"-force"}, {"-cache"}, {"-preset", "speed"},
		{"-invalidation-poll-interval", "1s"}, {"-batch-mode", "transactional"}, {"-workers", "2"}, {"-whole-word"},
	} {
		if code, _, stderr := runDict(server, "", global, "status"); code != exitCodeUsage || stderr == "" {
			t.Errorf("%v: exit code %d, stderr %q, want %d", global, code, stderr, exitCodeUsage)
		}
	}
	for _, args := range [][]string{
		{"status", "--cursor", "abc"}, {"status", "--limit", "3"}, {"diff", "--allow-empty"},
		{"list", "--source", "x"}, {"prune", "--expected-version", "x"}, {"find", "--limit", "3", "x"},
		{"find"}, {"find", "a", "b"}, {"status", "a"},
	} {
		if code, _, stderr := runDict(server, `["x"]`, nil, args...); code != exitCodeUsage || stderr == "" {
			t.Errorf("%v: exit code %d, stderr %q, want %d", args, code, stderr, exitCodeUsage)
		}
	}
	if keys := server.Keys(); len(keys) != 0 {
		t.Errorf("rejected commands wrote %v", keys)
	}
	for _, args := range [][]string{{"status"}, {"list"}, {"prune"}, {"find", "x"}, {"diff"}} {
		args = append([]string{args[0], "--case-sensitive"}, args[1:]...)
		if code, _, stderr := runDict(server, `["x"]`, nil, args...); code != 0 {
			t.Errorf("%v: exit code %d, stderr %q, want 0", args, code, stderr)
		}
	}
}

func TestDictionaryHelp(t *testing.T) {
	for _, tc := range []struct{ args, want string }{
		{"-h", "copy-v2"}, {"--help", "copy-v2"}, {"list -h", "-cursor"}, {"find --help", "<text> | -"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(append([]string{"dictionary"}, strings.Fields(tc.args)...), &stdout, &stderr, createService)
		if code != 0 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("dictionary %s: exit code %d, stderr %q, want 0 and %q", tc.args, code, stderr.String(), tc.want)
		}
	}
}

func TestDictionaryCLIGuards(t *testing.T) {
	cases := [][]string{
		{}, {"bogus"}, {"replace"}, {"replace", "--expected-version", "token"}, {"copy-v2", "--expected-version", "token"}, {"list", "--limit", "0"}}
	for _, args := range cases {
		var stderr bytes.Buffer
		if _, err := parseDictionary(args, strings.NewReader(`[]`), &stderr); err == nil {
			t.Fatal("accepted", args)
		}
	}
	for _, input := range []string{`["a"] []`, `[1]`, `no`} {
		var stderr bytes.Buffer
		if _, err := parseDictionary([]string{"diff"}, strings.NewReader(input), &stderr); err == nil {
			t.Fatal("accepted", input)
		}
	}
}
