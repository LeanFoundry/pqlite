package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/LeanFoundry/pqlite/cli"
	pqserver "github.com/LeanFoundry/pqlite/server"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
	"github.com/LeanFoundry/pqlite/internal/repl/peerlink"
	"github.com/LeanFoundry/pqlite/replication/backups"
	"github.com/LeanFoundry/pqlite/replication/stream"
	"github.com/LeanFoundry/pqlite/replication/streamserve"
)

const (
	// database is the name of the database in the stream and backup layout of S3, the one a one-node server of
	// package pgserve uses, so that either can restore what the other streamed.
	database = "pg"
	// minKeyLen is the shortest cluster key.
	minKeyLen = 32
	// defaultSchedule is the schedule of the backups with --s3: every day at 00:00 UTC.
	defaultSchedule = "0 0 * * *"
)

// The names of the environment variables of the S3 settings: ENDPOINT and REGION stand in for --s3-endpoint and
// --s3-region, the keys have no flag.
const (
	envPrefix    = "PQLITE_S3_"
	envAccessKey = envPrefix + "ACCESS_KEY_ID"
	envSecretKey = envPrefix + "SECRET_KEY"
)

// options are the flags that the extension adds to serve.
type options struct {
	primary, listen, keyFile, admin string
	s3, s3Endpoint, s3Region        string
	streamInterval                  time.Duration
	schedule                        string
	retain, months                  int

	fs *flag.FlagSet
	// keys and backup are what active made of the flags.
	keys   [][]byte
	backup backups.BackupConfig
}

// newExtension returns the extension of pqlite serve: the replication and S3 flags, the server that they turn on,
// and the restore command.
func newExtension() *cli.Extension {
	o := &options{}
	return &cli.Extension{
		Flags:    o.addFlags,
		Active:   o.active,
		Serve:    o.serve,
		Commands: map[string]func([]string, io.Writer, io.Writer) int{"restore": restoreCommand},
	}
}

// addFlags defines the flags of serve.
func (o *options) addFlags(fs *flag.FlagSet) {
	o.fs = fs
	fs.StringVar(&o.primary, "primary", "", "run as a streaming replica of the primary at this host:port (needs --cluster-key-file)")
	fs.StringVar(&o.listen, "listen", stream.DefaultListen, "address on which a primary serves its replicas (with --cluster-key-file)")
	fs.StringVar(&o.keyFile, "cluster-key-file", "", "file with the cluster key shared by a primary and its replicas, or a comma-separated list for a rotation")
	fs.StringVar(&o.admin, "admin", "127.0.0.1:8080", "address of the admin, health and metrics routes (no authentication)")
	fs.StringVar(&o.s3, "s3", "", "S3 target s3://bucket/prefix for backups and the change stream (keys in $"+envAccessKey+" and $"+envSecretKey+")")
	fs.StringVar(&o.s3Endpoint, "s3-endpoint", os.Getenv(envPrefix+"ENDPOINT"), "endpoint URL of the S3 service, required with --s3 (default: $"+envPrefix+"ENDPOINT)")
	fs.StringVar(&o.s3Region, "s3-region", os.Getenv(envPrefix+"REGION"), "region of the S3 service (default: $"+envPrefix+"REGION, then "+backup.DefaultS3Region+")")
	fs.DurationVar(&o.streamInterval, "stream-interval", backup.DefaultStreamInterval, "how often the new changes go to S3 as a segment; 0 turns the stream off (with --s3)")
	fs.StringVar(&o.schedule, "backup-schedule", defaultSchedule, "five-field cron in UTC for the backups, empty for none (with --s3)")
	fs.IntVar(&o.retain, "backup-retain", backup.DefaultRetain, "backups to keep, at least 1 (with --s3)")
	fs.IntVar(&o.months, "backup-months", 12, "calendar months that keep their newest backup beyond the retention by days, 0 for none (with --s3)")
}

// s3Flags are the flags that mean nothing without --s3.
var s3Flags = []string{"s3-endpoint", "s3-region", "stream-interval", "backup-schedule", "backup-retain", "backup-months"}

// active reports whether --primary, --cluster-key-file or --s3 is given, and if so checks the flags and reads the
// keys. A flag of the extension that has nothing to act on is an error.
func (o *options) active() (bool, error) {
	set := map[string]bool{}
	o.fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	on := o.primary != "" || o.keyFile != "" || o.s3 != ""
	for _, name := range s3Flags {
		if set[name] && o.s3 == "" {
			return false, fmt.Errorf("--%s needs --s3", name)
		}
	}
	if set["listen"] && o.keyFile == "" {
		return false, errors.New("--listen needs --cluster-key-file")
	}
	if set["admin"] && !on {
		return false, errors.New("--admin needs --primary, --cluster-key-file or --s3")
	}
	if !on {
		return false, nil
	}

	if o.primary != "" {
		if a, err := peerlink.ParseAddr(o.primary); err != nil || a.NonVoter {
			return false, fmt.Errorf("--primary: want the host:port of the primary without #nonvoter, got %q", o.primary)
		}
		if o.keyFile == "" {
			return false, errors.New("--primary needs --cluster-key-file")
		}
	}
	if o.keyFile != "" {
		keys, err := readKeyFiles(o.keyFile)
		if err != nil {
			return false, fmt.Errorf("--cluster-key-file: %w", err)
		}
		o.keys = keys
	}
	if o.s3 != "" {
		b, err := o.backupConfig()
		if err != nil {
			return false, err
		}
		o.backup = b
	}
	return true, nil
}

// backupConfig is the backup configuration of the S3 flags, with the validation and the defaults of
// SQLRAFT_BACKUP_S3 and its companions.
func (o *options) backupConfig() (backups.BackupConfig, error) {
	b := backups.BackupConfig{S3: o.s3, Endpoint: o.s3Endpoint, Region: o.s3Region, Schedule: strings.TrimSpace(o.schedule),
		Retain: o.retain, Months: o.months, StreamInterval: o.streamInterval,
		AccessKey: os.Getenv(envAccessKey), SecretKey: os.Getenv(envSecretKey)}
	switch {
	case !strings.HasPrefix(b.S3, "s3://") || len(b.S3) <= len("s3://"):
		return b, fmt.Errorf("--s3: want s3://bucket/prefix, got %q", b.S3)
	case b.Endpoint == "":
		return b, errors.New("--s3-endpoint: required with --s3")
	case o.retain < 1:
		return b, fmt.Errorf("--backup-retain: want a positive integer, got %d", o.retain)
	case o.months < 0:
		return b, fmt.Errorf("--backup-months: want a non-negative integer, got %d", o.months)
	case o.streamInterval < 0:
		return b, fmt.Errorf("--stream-interval: want a duration like 1m, or 0 for no stream, got %v", o.streamInterval)
	}
	if o.months == 0 {
		b.Months = -1 // BackupConfig.Months: negative keeps no monthly backups
	}
	b, err := backups.NormalizeBackupConfig(b)
	if err != nil {
		return b, fmt.Errorf("--s3: %w (keys come from $%s and $%s)", err, envAccessKey, envSecretKey)
	}
	return b, nil
}

// serve runs the stream node in place of the server of serve: a primary, with the S3 backups and the change stream
// if --s3 is given, or a replica.
func (o *options) serve(ctx context.Context, cfg pqserver.Config, lns []net.Listener) error {
	admin, err := net.Listen("tcp", o.admin)
	if err != nil {
		return fmt.Errorf("--admin: %w", err)
	}
	var h slog.Handler = slog.NewTextHandler(io.Discard, nil)
	if cfg.Log != nil {
		h = slog.NewTextHandler(cfg.Log.Writer(), nil)
	}
	return streamserve.Run(ctx, streamserve.Config{
		Stream: stream.Config{
			DataDir: cfg.Dir, Listen: o.listen, Primary: o.primary, ClusterKeys: o.keys, Database: database,
			PQLiteSettings: cfg.Settings, User: cfg.User, Password: cfg.Password, Auth: cfg.Auth, Version: cfg.Version, Log: cfg.Log,
			Logger: slog.New(h),
		},
		Backup: o.backup,
	}, mergeListeners(lns), admin)
}

// readKeyFiles reads the cluster keys of a comma-separated list of files: each file holds one key as raw bytes or as
// hex or base64 text, whatever is left after trimming white space, at least minKeyLen bytes.
func readKeyFiles(list string) ([][]byte, error) {
	var keys [][]byte
	for _, f := range strings.Split(list, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		b = []byte(strings.TrimSpace(string(b)))
		if len(b) < minKeyLen {
			return nil, fmt.Errorf("%s: key is %d bytes, want at least %d", f, len(b), minKeyLen)
		}
		keys = append(keys, b)
	}
	if len(keys) == 0 {
		return nil, errors.New("no key file listed")
	}
	return keys, nil
}

// mergeListeners returns one listener that accepts on every one of lns, for a node that serves PostgreSQL clients on
// one: the TCP addresses and the Unix socket of serve. It closes them all with itself.
func mergeListeners(lns []net.Listener) net.Listener {
	if len(lns) == 1 {
		return lns[0]
	}
	m := &multiListener{lns: lns, accepted: make(chan accepted), done: make(chan struct{})}
	for _, ln := range lns {
		go m.accept(ln)
	}
	return m
}

type accepted struct {
	conn net.Conn
	err  error
}

type multiListener struct {
	lns      []net.Listener
	accepted chan accepted
	done     chan struct{}
	once     sync.Once
}

// accept passes what ln accepts on, until ln fails or m closes.
func (m *multiListener) accept(ln net.Listener) {
	for {
		c, err := ln.Accept()
		select {
		case m.accepted <- accepted{c, err}:
		case <-m.done:
			if c != nil {
				c.Close()
			}
			return
		}
		if err != nil {
			return
		}
	}
}

func (m *multiListener) Accept() (net.Conn, error) {
	select {
	case a := <-m.accepted:
		return a.conn, a.err
	case <-m.done:
		return nil, net.ErrClosed
	}
}

func (m *multiListener) Close() error {
	var errs []error
	m.once.Do(func() {
		close(m.done)
		for _, ln := range m.lns {
			errs = append(errs, ln.Close())
		}
	})
	return errors.Join(errs...)
}

// Addr is the address of the first listener, which the log line of the ready server names.
func (m *multiListener) Addr() net.Addr { return m.lns[0].Addr() }
