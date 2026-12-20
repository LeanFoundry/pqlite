package pgnum

// TestCorpus replays testdata/corpus/<op>.tsv.gz, recorded from PostgreSQL 18.7 by record_test.go
// (tag pgrecord): every row is an operand pair with the result text, or the SQLSTATE and message.

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// corpusFuncs maps a recorded operator to its Go function; b is "-" for a one-operand operator.
// A recorded file without an entry is skipped.
var corpusFuncs = map[string]func(a, b string) (string, error){
	"add":   func(a, b string) (string, error) { return binary(a, b, Add) },
	"sub":   func(a, b string) (string, error) { return binary(a, b, Sub) },
	"mul":   func(a, b string) (string, error) { return binary(a, b, Mul) },
	"div":   func(a, b string) (string, error) { return binary(a, b, Div) },
	"mod":   func(a, b string) (string, error) { return binary(a, b, Mod) },
	"sqrt":  func(a, _ string) (string, error) { return unary(a, Sqrt) },
	"ln":    func(a, _ string) (string, error) { return unary(a, Ln) },
	"exp":   func(a, _ string) (string, error) { return unary(a, Exp) },
	"power": func(a, b string) (string, error) { return binary(a, b, Power) },
	"round": func(a, b string) (string, error) {
		return withScale(a, b, Round)
	},
	"trunc": func(a, b string) (string, error) {
		return withScale(a, b, Trunc)
	},
}

func binary(a, b string, f func(x, y Var) (Var, error)) (string, error) {
	x, err := Parse(a)
	if err != nil {
		return "", err
	}
	y, err := Parse(b)
	if err != nil {
		return "", err
	}
	r, err := f(x, y)
	if err != nil {
		return "", err
	}
	return r.String(), nil
}

func unary(a string, f func(x Var) (Var, error)) (string, error) {
	x, err := Parse(a)
	if err != nil {
		return "", err
	}
	r, err := f(x)
	if err != nil {
		return "", err
	}
	return r.String(), nil
}

func withScale(a, b string, f func(x Var, scale int32) (Var, error)) (string, error) {
	x, err := Parse(a)
	if err != nil {
		return "", err
	}
	scale, err := strconv.ParseInt(b, 10, 32)
	if err != nil {
		return "", err
	}
	r, err := f(x, int32(scale))
	if err != nil {
		return "", err
	}
	return r.String(), nil
}

// show shortens long operands in a failure message.
func show(s string) string {
	if len(s) > 80 {
		return fmt.Sprintf("%s...(%d bytes)", s[:60], len(s))
	}
	return s
}

func TestCorpus(t *testing.T) {
	for _, op := range corpusOps {
		t.Run(op, func(t *testing.T) {
			fn := corpusFuncs[op]
			if fn == nil {
				t.Skipf("no Go function for %s yet", op)
			}
			f, err := os.Open("testdata/corpus/" + op + ".tsv.gz")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			zr, err := gzip.NewReader(f)
			if err != nil {
				t.Fatal(err)
			}
			sc := bufio.NewScanner(zr)
			sc.Buffer(nil, 16<<20)
			rows, bad := 0, 0
			for sc.Scan() {
				line := sc.Text()
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				rows++
				fields := strings.Split(line, "\t")
				a, b := fields[0], fields[1]
				got, err := fn(a, b)
				var want string
				switch fields[2] {
				case "ok":
					want = fields[3]
					if err != nil {
						got = "error " + errText(err)
					}
				case "err":
					msg, uerr := strconv.Unquote(fields[4])
					if uerr != nil {
						t.Fatalf("bad quoted message %s", fields[4])
					}
					want = "error " + fields[3] + ": " + msg
					if err != nil {
						got = "error " + errText(err)
					}
				default:
					t.Fatalf("bad row %q", show(line))
				}
				if got != want {
					bad++
					if bad <= 40 {
						t.Errorf("%s(%s, %s) = %s; want %s", op, show(a), show(b), show(got), show(want))
					}
				}
			}
			if err := sc.Err(); err != nil {
				t.Fatal(err)
			}
			if rows != corpusRows {
				t.Errorf("%d rows, want %d", rows, corpusRows)
			}
			if bad > 0 {
				t.Errorf("%d of %d rows differ", bad, rows)
			}
		})
	}
}

func errText(err error) string {
	if pe, ok := err.(*pgerr.Error); ok {
		return pe.Code + ": " + pe.Message
	}
	return "non-pgerr " + err.Error()
}
