package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/diagnostics"
	"github.com/douglasjarquin/sum/apps/sum/internal/redact"
)

func runDoctor(base string, args []string) error {
	jsonOutput := false
	export := ""
	for index := 0; index < len(args); index++ {
		switch args[index] {
		case "--json":
			jsonOutput = true
		case "--export":
			index++
			if index >= len(args) || args[index] == "" {
				return errors.New("usage: sum doctor [--json] [--export PATH]")
			}
			export = args[index]
		default:
			return errors.New("usage: sum doctor [--json] [--export PATH]")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	report, err := diagnostics.Run(ctx, diagnostics.Options{BaseDir: base})
	if err != nil {
		return err
	}
	if export != "" {
		if err = diagnostics.WriteExport(report, export); err != nil {
			return errors.New(redact.String(err.Error()))
		}
	}
	if jsonOutput {
		body, err := diagnostics.JSON(report)
		if err != nil {
			return err
		}
		fmt.Print(string(body))
	} else {
		fmt.Print(diagnostics.Text(report))
	}
	if export != "" {
		fmt.Fprintf(os.Stderr, "diagnostic export written: %s\n", redact.String(export))
	}
	return nil
}
