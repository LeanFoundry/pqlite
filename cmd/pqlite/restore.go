package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/LeanFoundry/pqlite/internal/repl/backup"
	"github.com/LeanFoundry/pqlite/replication/backups"
	"github.com/LeanFoundry/pqlite/replication/stream"
)

// restoreArgs are the arguments of the restore command.
type restoreArgs struct {
	S3, Endpoint, Region string
	To                   string
	Index                uint64
	Time                 time.Time
}

// parseRestoreArgs reads the arguments after "restore". Index and time are exclusive.
func parseRestoreArgs(args []string, stderr io.Writer) (restoreArgs, error) {
	a := restoreArgs{Endpoint: os.Getenv(envPrefix + "ENDPOINT"), Region: os.Getenv(envPrefix + "REGION")}
	var at string
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: pqlite restore --s3 s3://bucket/prefix --s3-endpoint URL --to DIR [--s3-region R] [--index N | --time RFC3339]")
		fs.PrintDefaults()
	}
	fs.StringVar(&a.S3, "s3", "", "the S3 target, s3://bucket/prefix")
	fs.StringVar(&a.Endpoint, "s3-endpoint", a.Endpoint, "endpoint URL of the S3 service (default: $"+envPrefix+"ENDPOINT)")
	fs.StringVar(&a.Region, "s3-region", a.Region, "region of the S3 service (default: $"+envPrefix+"REGION, then "+backup.DefaultS3Region+")")
	fs.StringVar(&a.To, "to", "", "the data directory to build; it must not hold a database yet")
	fs.Uint64Var(&a.Index, "index", 0, "the last change to apply")
	fs.StringVar(&at, "time", "", "apply the changes committed at or before this RFC 3339 time")
	if err := fs.Parse(args); err != nil {
		return a, err
	}
	switch {
	case fs.NArg() > 0:
		return a, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case a.S3 == "":
		return a, errors.New("--s3 s3://bucket/prefix is required")
	case a.To == "":
		return a, errors.New("--to DIR is required")
	}
	if at != "" {
		if a.Index != 0 {
			return a, errors.New("--index and --time are exclusive")
		}
		t, err := time.Parse(time.RFC3339, at)
		if err != nil {
			return a, fmt.Errorf("--time: %w", err)
		}
		a.Time = t
	}
	return a, nil
}

// restoreCommand is pqlite restore: it builds the data directory --to from the newest base before the point and the
// segments after it, which the S3 stream of a server put in the target. It returns the exit code.
func restoreCommand(args []string, stdout, stderr io.Writer) int {
	lg := log.New(stderr, "pqlite: ", log.LstdFlags|log.Lmsgprefix)
	a, err := parseRestoreArgs(args, stderr)
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			lg.Printf("FATAL: restore: %v", err)
		}
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := restore(ctx, a, stdout); err != nil {
		lg.Printf("FATAL: restore: %v", err)
		return 1
	}
	return 0
}

// restore builds the data directory of a restore command and says what it built on out.
func restore(ctx context.Context, a restoreArgs, out io.Writer) error {
	cfg, err := backups.NormalizeBackupConfig(backups.BackupConfig{S3: a.S3, Endpoint: a.Endpoint, Region: a.Region,
		AccessKey: os.Getenv(envAccessKey), SecretKey: os.Getenv(envSecretKey)})
	if err != nil {
		return fmt.Errorf("%w (keys come from $%s and $%s)", err, envAccessKey, envSecretKey)
	}
	archive, err := backups.NewBackupArchive(cfg)
	if err != nil {
		return err
	}
	objects, err := backup.S3Objects(cfg.Options())
	if err != nil {
		return err
	}
	res, err := stream.Restore(ctx, stream.RestoreOptions{Archive: archive, Objects: objects,
		Database: database, Dir: a.To, Index: a.Index, Time: a.Time})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "restored %s to index %d (base %s at index %d, %d segments)\n", a.To, res.Index, res.BackupID, res.BaseIndex, res.Segments)
	if res.Note != "" {
		fmt.Fprintln(out, res.Note)
	}
	return nil
}
