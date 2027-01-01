package tui

import (
	"errors"
	"flag"
	"fmt"
	"slices"
)

// Command runs "karya continue" and "karya resume": the terminal UI with the
// words after the command read as the prompt or the session id.
func Command(name string, args []string) int { return run(name, args) }

// commandWord finds the command written after flags ("karya --bypass continue").
func commandWord(words []string) (string, []string) {
	if len(words) > 0 && (words[0] == "continue" || words[0] == "resume") {
		return words[0], words[1:]
	}
	return "", words
}

// parseInterleaved parses flags written before, between and after the words.
func parseInterleaved(fl *flag.FlagSet, args []string) (words []string, err error) {
	var rest []string // after "--": words only
	if i := slices.Index(args, "--"); i >= 0 {
		args, rest = args[:i], args[i+1:]
	}
	for {
		if err := fl.Parse(args); err != nil {
			return nil, err
		}
		if fl.NArg() == 0 {
			return append(words, rest...), nil
		}
		words = append(words, fl.Arg(0))
		args = fl.Args()[1:]
	}
}

// subcommandWords is what the words of "karya [sub]" mean.
func subcommandWords(sub string, words []string) (prompt, id string, err error) {
	switch {
	case len(words) == 0:
	case sub == "":
		err = fmt.Errorf("unknown command %q (see karya help)", words[0])
	case len(words) > 1:
		err = errors.New(map[string]string{"continue": "karya continue takes one prompt: put it in quotes", "resume": "karya resume takes one session id"}[sub])
	case sub == "continue":
		prompt = words[0]
	default:
		id = words[0]
	}
	return prompt, id, err
}
