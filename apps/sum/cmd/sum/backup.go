package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/backup"
	"github.com/douglasjarquin/sum/apps/sum/internal/redact"
)

func parseBackupArgs(args []string) (runtimeDir string, jsonOutput bool, positional []string, err error) {
	for index := 0; index < len(args); index++ {
		switch args[index] {
		case "--json":
			jsonOutput = true
		case "--runtime":
			index++
			if index >= len(args) || args[index] == "" {
				return "", false, nil, errors.New("flag --runtime requires a directory")
			}
			runtimeDir = args[index]
		default:
			if len(args[index]) == 0 || args[index][0] == '-' {
				return "", false, nil, fmt.Errorf("unknown flag %s", args[index])
			}
			positional = append(positional, args[index])
		}
	}
	return runtimeDir, jsonOutput, positional, nil
}

func printJSON(value any) error {
	body, err := json.MarshalIndent(redact.Value(value), "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(body))
	return nil
}

func runBackup(defaultRuntime string, args []string) error {
	runtimeDir, jsonOutput, positional, err := parseBackupArgs(args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: sum backup [--json] [--runtime DIR] DEST")
	}
	if runtimeDir == "" {
		runtimeDir = defaultRuntime
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	report, err := backup.Backup(ctx, runtimeDir, positional[0])
	if err != nil {
		return err
	}
	if jsonOutput {
		return printJSON(report)
	}
	fmt.Printf("backup complete: %s\n", redact.String(report.BackupDir))
	fmt.Printf("database sha256: %s; supporting artifacts: %d; credential custody exported: %t\n", report.DatabaseSHA, report.ArtifactCount, report.Manifest.CredentialCustodyIncluded)
	fmt.Println("provider connection custody and engine auth.json were not exported; reauthentication may be required after restoration on another host")
	return nil
}

func runRestore(defaultRuntime string, args []string) error {
	runtimeDir, jsonOutput, positional, err := parseBackupArgs(args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: sum restore [--json] [--runtime DIR] BACKUP")
	}
	if runtimeDir == "" {
		runtimeDir = defaultRuntime
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	report, err := backup.Restore(ctx, positional[0], runtimeDir)
	if err != nil {
		return err
	}
	if jsonOutput {
		return printJSON(report)
	}
	fmt.Printf("restore complete: %s\n", redact.String(report.RuntimeDir))
	fmt.Printf("backup database sha256: %s; restored database sha256: %s; supporting artifacts: %d; custody preserved: %t\n", report.BackupDatabaseSHA256, report.DatabaseSHA256, report.ArtifactCount, report.CustodyPreserved)
	if len(report.ReauthRequired) != 0 {
		fmt.Printf("reauthentication required for connections: %v\n", report.ReauthRequired)
	}
	if report.CleanupWarning != "" {
		fmt.Printf("warning: %s\n", redact.String(report.CleanupWarning))
	}
	fmt.Println("start the host only after reviewing reconciliation; uncertain external writes are retained for confirmation and are not blindly replayed")
	return nil
}
