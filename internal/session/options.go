package session

import (
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/gucval"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// applyStartup sets what the startup packet carries: the options parameter
// first, then every other parameter in name order.
func (s *Session) applyStartup(params map[string]string) error {
	if opts, ok := params["options"]; ok {
		if err := s.applyOptions(opts); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range params {
			if k != "options" && !yield(k) {
				return
			}
		}
	}) {
		if _, err := s.setVar(name, ptr(params[name]), false, modeStartup); err != nil {
			return err
		}
	}
	return nil
}

func ptr(s string) *string { return &s }

// splitOpts is pg_split_opts: the options string cut at white space, where a
// backslash makes the next character part of the argument.
func splitOpts(s string) []string {
	var args []string
	var cur []byte
	in := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if gucval.IsSpace(c) {
			if in {
				args = append(args, string(cur))
				cur, in = cur[:0], false
			}
			continue
		}
		in = true
		if c == '\\' {
			if i++; i == len(s) {
				break
			}
			c = s[i]
		}
		cur = append(cur, c)
	}
	if in {
		args = append(args, string(cur))
	}
	return args
}

// applyOptions reads the options parameter as postgres reads its command
// line. Only -c name=value and --name=value exist; any other argument is the
// error getopt would make of it.
func (s *Session) applyOptions(opts string) error {
	argv := append([]string{"postgres"}, splitOpts(opts)...)
	optind := 1
loop:
	for optind < len(argv) {
		arg := argv[optind]
		switch {
		case arg == "--":
			optind++
			break loop
		case len(arg) < 2 || arg[0] != '-':
			break loop
		case arg[1] != 'c' && arg[1] != '-':
			// glibc stays in an argument until its last character is read
			if len(arg) == 2 {
				optind++
			}
			return badOption(argv, optind-1)
		}
		letter, optarg := arg[1], arg[2:]
		optind++
		if letter == 'c' && optarg == "" {
			if optind == len(argv) {
				return badOption(argv, optind-1)
			}
			optarg = argv[optind]
			optind++
		}
		name, value, hasValue := strings.Cut(optarg, "=")
		if !hasValue {
			if letter == '-' {
				return pgerr.New("42601", "--%s requires a value", optarg)
			}
			return pgerr.New("42601", "-c %s requires a value", optarg)
		}
		if _, err := s.setVar(strings.ReplaceAll(name, "-", "_"), &value, false, modeStartup); err != nil {
			return err
		}
	}
	if optind < len(argv) {
		return badOption(argv, optind)
	}
	return nil
}

func badOption(argv []string, i int) error {
	e := pgerr.New("42601", "invalid command-line argument for server process: %s", argv[i])
	e.Hint = `Try "postgres --help" for more information.`
	return e
}
