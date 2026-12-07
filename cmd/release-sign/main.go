package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/bdatdo0601/fleet/internal/release"
)

func main() {
	dir := flag.String("dir", "", "directory holding fleet-darwin-arm64 and fleet-darwin-amd64")
	commit := flag.String("commit", "", "release commit SHA")
	seq := flag.Int64("seq", 0, "release sequence (the commit's Unix time)")
	builtAt := flag.String("built-at", "", "release build time (RFC 3339)")
	flag.Parse()

	if *dir == "" || *commit == "" || *seq <= 0 || *builtAt == "" {
		fmt.Fprintln(os.Stderr, "usage: release-sign --dir DIR --commit SHA --seq UNIX_TIME --built-at RFC3339")
		os.Exit(1)
	}

	m, err := release.SignDir(release.SignDirOptions{
		Dir:        *dir,
		Commit:     *commit,
		Seq:        *seq,
		BuiltAt:    *builtAt,
		Ed25519Key: os.Getenv("FLEET_RELEASE_SIGNING_KEY"),
		MLDSAKey:   os.Getenv("FLEET_RELEASE_SIGNING_KEY_MLDSA"),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("signed release %s (seq %d) in %s\n", m.ShortCommit(), m.Seq, *dir)
}
