// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/skyoo2003/acor/pkg/acor"
)

const dictionaryCopyV2 = "copy-v2"
const dictionaryReplace = "replace"
const dictionaryDiff = "diff"
const dictionaryList = "list"
const dictionaryPageSize = 1000

const dictionaryFind = "find"
const dictionaryUsage = `Usage:
  acor [global options] dictionary <command> [options]

Commands:
  list       page through the keywords
  find       find matches in <text>, or in stdin with -
  diff       compare with a JSON string array on stdin
  replace    publish a JSON string array from stdin
  status     show versions and refresh state
  copy-v2    publish the keywords of a V2 collection
  prune      delete expired versions

"acor dictionary <command> -h" lists the options of a command.
`

type dictionaryConfig struct {
	command    string
	expected   string
	allowEmpty bool
	cursor     string
	limit      int
	source     string
	sensitive  bool
	words      []string
	text       string
}

func dispatchDictionary(connection *acor.AhoCorasickArgs, opts *commandOptions, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if err := validateDictionaryFlags(connection, opts); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitCodeUsage
	}
	return runDictionary(connection, args, stdin, stdout, stderr)
}

// validateDictionaryFlags rejects global flags that dictionary would otherwise ignore.
func validateDictionaryFlags(connection *acor.AhoCorasickArgs, opts *commandOptions) error {
	switch {
	case opts.dryRun || opts.keepOldKeys || opts.force:
		return errors.New("migration flags do not apply to dictionary")
	case connection.EnableCache || connection.Preset != acor.PresetNone || opts.pollFlagSet:
		return errors.New("-cache, -preset and -invalidation-poll-interval do not apply to dictionary")
	case opts.batchFlagsSet || opts.parallelFlagsSet || opts.matchFlagsSet:
		return errors.New("batch, parallel and matching flags do not apply to dictionary")
	default:
		return nil
	}
}

// newFlagSet registers only the flags the command uses, so any other is an error.
func (c *dictionaryConfig) newFlagSet() (*flag.FlagSet, error) {
	fs := flag.NewFlagSet("dictionary "+c.command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&c.sensitive, "case-sensitive", false, "persisted case policy")
	switch c.command {
	case dictionaryList:
		fs.StringVar(&c.cursor, "cursor", "", "page cursor (version must still be active)")
		fs.IntVar(&c.limit, "limit", dictionaryPageSize, "page size")
	case dictionaryReplace, dictionaryCopyV2:
		fs.StringVar(&c.expected, "expected-version", "", "required opaque version")
		fs.BoolVar(&c.allowEmpty, "allow-empty", false, "allow an empty replacement")
		if c.command == dictionaryCopyV2 {
			fs.StringVar(&c.source, "source", "", "source V2 collection name")
		}
	case dictionaryFind, dictionaryDiff, "status", "prune":
	default:
		return nil, fmt.Errorf("unknown dictionary command %q", c.command)
	}
	return fs, nil
}

func writeDictionaryUsage(w io.Writer, fs *flag.FlagSet) {
	argument := ""
	if fs.Name() == "dictionary "+dictionaryFind {
		argument = " <text> | -"
	}
	_, _ = fmt.Fprintf(w, "Usage:\n  acor [global options] %s [options]%s\n\nOptions:\n", fs.Name(), argument)
	fs.SetOutput(w)
	fs.PrintDefaults()
}

func parseDictionary(args []string, stdin io.Reader, stderr io.Writer) (*dictionaryConfig, error) {
	if len(args) == 0 {
		return nil, errors.New("dictionary requires list, find, diff, replace, status, copy-v2 or prune")
	}
	if args[0] == "-h" || args[0] == "-help" || args[0] == "--help" {
		_, _ = fmt.Fprint(stderr, dictionaryUsage)
		return nil, flag.ErrHelp
	}
	c := &dictionaryConfig{command: args[0]}
	fs, err := c.newFlagSet()
	if err != nil {
		return nil, err
	}
	if err = fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			writeDictionaryUsage(stderr, fs)
		}
		return nil, err
	}
	err = c.validate(fs.NArg())
	if err != nil {
		return nil, err
	}
	switch c.command {
	case dictionaryFind:
		c.text, err = textInput(stdin, fs.Arg(0))
	case dictionaryReplace, dictionaryDiff:
		err = c.readInput(stdin)
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}
func (c *dictionaryConfig) validate(arguments int) error {
	if c.command == dictionaryFind {
		if arguments != 1 {
			return errors.New("dictionary find requires exactly one argument, after its options")
		}
		return nil
	}
	if arguments != 0 {
		return errors.New("dictionary input is a JSON string array on stdin")
	}
	if (c.command == dictionaryReplace || c.command == dictionaryCopyV2) && c.expected == "" {
		return errors.New("--expected-version is required")
	}
	if c.command == dictionaryCopyV2 && c.source == "" {
		return errors.New("--source is required")
	}
	if c.command == dictionaryList && c.limit <= 0 {
		return errors.New("--limit must be positive")
	}
	return nil
}
func (c *dictionaryConfig) readInput(stdin io.Reader) error {
	decoder := json.NewDecoder(stdin)
	if err := decoder.Decode(&c.words); err != nil {
		return err
	}
	var extra interface{}
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("expected one JSON array")
	}
	if c.command == dictionaryReplace && len(c.words) == 0 && !c.allowEmpty {
		return errors.New("empty replacement requires --allow-empty")
	}
	return nil
}
func runDictionary(connection *acor.AhoCorasickArgs, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c, err := parseDictionary(args, stdin, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitCodeUsage
	}
	ctx := context.Background()
	v, err := acor.OpenVersioned(ctx, &acor.VersionedOptions{Redis: *connection, CaseSensitive: c.sensitive})
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() { _ = v.Close() }()
	result, err := c.execute(ctx, v)
	if err != nil {
		if result != nil {
			_ = json.NewEncoder(stdout).Encode(result)
		}
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if err = json.NewEncoder(stdout).Encode(result); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// optional turns a nil pointer into a nil interface, so a failure without a result
// prints none, while a partial result returned with an error is still printed.
func optional[T any](result *T, err error) (interface{}, error) {
	if result == nil {
		return nil, err
	}
	return result, err
}
func (c *dictionaryConfig) execute(ctx context.Context, v *acor.VersionedCollection) (interface{}, error) {
	switch c.command {
	case "status":
		return v.Status(), nil
	case dictionaryReplace:
		return optional(v.Replace(ctx, acor.Version(c.expected), c.words))
	case "prune":
		return optional(v.Prune(ctx))
	case dictionaryCopyV2:
		return optional(v.CopyV2(ctx, c.source, acor.Version(c.expected), &acor.V2CopyOptions{RejectEmpty: !c.allowEmpty}))
	case dictionaryFind:
		matches, err := v.FindMatches(ctx, c.text, nil)
		if err != nil {
			return nil, err
		}
		return matchesJSON(matches), nil
	case dictionaryList, dictionaryDiff:
		s, err := v.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		defer func() { _ = s.Close(ctx) }()
		if c.command == dictionaryList {
			return optional(s.List(ctx, c.cursor, c.limit))
		}
		return optional(s.Diff(ctx, c.words))
	}
	return nil, errors.New("unknown dictionary command")
}
