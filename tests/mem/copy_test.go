package mem

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LeanFoundry/pqlite/tests/harness"
)

const tenk1DDL = `CREATE TABLE tenk1 (
	unique1 int4, unique2 int4, two int4, four int4, ten int4, twenty int4, hundred int4,
	thousand int4, twothousand int4, fivethous int4, tenthous int4, odd int4, even int4,
	stringu1 name, stringu2 name, string4 name)`

// lineGen is an io.Reader that produces rows of text COPY input until size bytes have been read.
type lineGen struct {
	size, n int64
	row     int
	buf     []byte
}

func (g *lineGen) Read(p []byte) (int, error) {
	if len(g.buf) == 0 {
		if g.n >= g.size {
			return 0, io.EOF
		}
		g.buf = fmt.Appendf(g.buf[:0], "%d\t%d\tpayload-%d-%s\n", g.row, g.row%97, g.row, "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx")
		g.row++
	}
	n := copy(p, g.buf)
	g.buf = g.buf[n:]
	g.n += int64(n)
	return n, nil
}

// TestCopyTenk loads tenk.data 5 times through COPY FROM STDIN and 5 times through COPY FROM a server
// file, then copies the 100,000 rows out to io.Discard.
func TestCopyTenk(t *testing.T) {
	path, err := filepath.Abs("../regress/pg18/data/tenk.data")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := harness.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	c, err := srv.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	if err := harness.Exec(ctx, c, tenk1DDL); err != nil {
		t.Fatal(err)
	}

	begin := time.Now()
	for i := range 5 {
		tag, err := c.CopyFrom(ctx, bytes.NewReader(data), "COPY tenk1 FROM STDIN")
		if err != nil {
			t.Fatalf("COPY FROM STDIN %d: %v", i, err)
		}
		if tag.RowsAffected() != 10000 {
			t.Fatalf("COPY FROM STDIN %d: %s, want 10000 rows", i, tag)
		}
	}
	t.Logf("5 × COPY tenk1 FROM STDIN: %v", time.Since(begin))

	begin = time.Now()
	for i := range 5 {
		sql := fmt.Sprintf("COPY tenk1 FROM '%s'", path)
		if err := harness.Exec(ctx, c, sql); err != nil {
			t.Fatalf("COPY FROM file %d: %v", i, err)
		}
	}
	t.Logf("5 × COPY tenk1 FROM '%s': %v", path, time.Since(begin))

	begin = time.Now()
	tag, err := c.CopyTo(ctx, io.Discard, "COPY tenk1 TO STDOUT")
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 100000 {
		t.Fatalf("COPY TO STDOUT: %s, want 100000 rows", tag)
	}
	t.Logf("COPY tenk1 TO STDOUT (100000 rows): %v", time.Since(begin))
	checkHWM(t, srv, "tenk.data loaded 10 times and copied out")

	t.Run("Large", func(t *testing.T) {
		const size = 50 * mb
		if err := harness.Exec(ctx, c, "CREATE TABLE big (id int4, g int4, payload text)"); err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		tag, err := c.CopyFrom(ctx, &lineGen{size: size}, "COPY big FROM STDIN")
		if err != nil {
			t.Fatal(err)
		}
		d := time.Since(begin)
		t.Logf("COPY big FROM STDIN of %d MB (%d rows): %v", size/mb, tag.RowsAffected(), d)
		if d > 60*time.Second {
			t.Errorf("took %v, want under 60 s", d)
		}
		begin = time.Now()
		out, err := c.CopyTo(ctx, io.Discard, "COPY big TO STDOUT")
		if err != nil {
			t.Fatal(err)
		}
		if out.RowsAffected() != tag.RowsAffected() {
			t.Errorf("COPY TO gave %d rows, want %d", out.RowsAffected(), tag.RowsAffected())
		}
		t.Logf("COPY big TO STDOUT: %v", time.Since(begin))
		checkHWM(t, srv, "50 MB loaded through COPY FROM STDIN")
	})
}
