package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/douglasjarquin/sum/apps/sum/internal/release"
)

func resolveCommit(source string) string {
	cmd := exec.Command("git", "-C", source, "rev-parse", "HEAD")
	out, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("sum-release", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	out := flags.String("out", "", "release output directory")
	version := flags.String("version", "dev", "release version metadata")
	commit := flags.String("commit", "", "commit metadata; defaults to the source checkout HEAD")
	source := flags.String("source", "", "apps/sum source directory")
	cache := flags.String("node-cache", "", "pinned node archive cache directory")
	nodeBase := flags.String("node-base-url", "https://nodejs.org/dist", "pinned node distribution base URL")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *out == "" {
		return errors.New("usage: sum-release --out DIR [--version VERSION] [--commit SHA] [--source DIR] [--node-cache DIR]")
	}
	root, err := filepath.Abs(*source)
	if *source == "" {
		root, err = filepath.Abs(filepath.Join(filepath.Dir(os.Args[0]), "..", ".."))
		if err == nil {
			if _, statErr := os.Stat(filepath.Join(root, "go.mod")); statErr != nil {
				root, err = filepath.Abs(".")
			}
		}
	}
	if err != nil {
		return err
	}
	if *commit == "" {
		*commit = resolveCommit(root)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := release.Package(ctx, release.Options{SourceDir: root, OutputDir: *out, Version: *version, Commit: *commit, NodeCacheDir: *cache, NodeBaseURL: *nodeBase})
	if err != nil {
		return err
	}
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(body))
	return nil
}
