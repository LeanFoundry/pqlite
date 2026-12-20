package stream

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// BenchmarkCommit is one INSERT of a 100-byte row per commit through the PostgreSQL port, without the change log
// (plain) and with it (logged: a cluster key, so the change is also written as a row of _pqlite_changes).
func BenchmarkCommit(b *testing.B) {
	for _, mode := range []string{"plain", "logged"} {
		b.Run(mode, func(b *testing.B) {
			ctx := context.Background()
			cfg := Config{DataDir: b.TempDir(), Database: "pg", Listen: "127.0.0.1:0"}
			if mode == "logged" {
				cfg.ClusterKeys = [][]byte{make([]byte, 32)}
			}
			s, err := Open(ctx, cfg)
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				b.Fatal(err)
			}
			go s.ServePG(ln)
			c, err := pgx.Connect(ctx, "postgres://postgres@"+ln.Addr().String()+"/postgres?sslmode=disable")
			if err != nil {
				b.Fatal(err)
			}
			defer c.Close(ctx)
			if _, err := c.Exec(ctx, `CREATE TABLE bench (id int PRIMARY KEY, body text)`); err != nil {
				b.Fatal(err)
			}
			body := strings.Repeat("x", 100)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := c.Exec(ctx, `INSERT INTO bench VALUES ($1, $2)`, i, body); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
