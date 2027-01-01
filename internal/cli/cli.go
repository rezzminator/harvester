// Package cli holds the flag-set and exit-code conventions harvester commands
// share: usage on stderr, --help exits 0, flags before or after positionals.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
)

func NewFlagSet(name, usage string, stderr io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, usage)
	}
	return flags
}

func ParseFlags(flags *flag.FlagSet, args []string) (int, bool) {
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, false
		}
		return 2, false
	}
	return 0, true
}

// ParseFlagsAnywhere accepts flags before or after positional arguments.
func ParseFlagsAnywhere(flags *flag.FlagSet, args []string) ([]string, int, bool) {
	positional := make([]string, 0, 2)
	// FlagSet.Parse consumes --. Separate its tail before parsing again
	// after each positional, or the second literal can become a flag.
	var literals []string
	if end := OptionIndex(args, "--"); end >= 0 {
		literals = args[end+1:]
		args = args[:end]
	}
	for {
		if code, ok := ParseFlags(flags, args); !ok {
			return nil, code, false
		}
		rest := flags.Args()
		if len(rest) == 0 {
			return append(positional, literals...), 0, true
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}
