package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func routinesUsage() string {
	return `sum routines - draft, preview, enable, and run routines

usage:
  sum routines list [--space SPACE] [--json]
  sum routines create [--space SPACE] (--spec-file PATH | --spec-stdin) [--request-id ID] [--json]
  sum routines inspect [--space SPACE] ROUTINE [--json]
  sum routines preview [--space SPACE] ROUTINE [COUNT] [--json]
  sum routines enable [--space SPACE] ROUTINE REVISION [--json]
  sum routines run [--space SPACE] ROUTINE [--request-id ID] [--json]
  sum routines run-inspect [--space SPACE] RUN_ID [--json]
  sum routines history [--space SPACE] ROUTINE [--json]
  sum routines pause [--space SPACE] ROUTINE REVISION [--json]
  sum routines resume [--space SPACE] ROUTINE REVISION [--json]
  sum routines delete [--space SPACE] ROUTINE REVISION [--json]

The routine spec is the JSON document the TUI /routine-create command accepts.
Space defaults to work.`
}

func runRoutines(runtimeDir string, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprintln(cliStdout, routinesUsage())
		return nil
	}
	client := cliConn{socket: filepath.Join(runtimeDir, "host.sock")}
	ctx := context.Background()
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list", "create", "inspect", "preview", "enable", "run", "run-inspect", "history", "pause", "resume", "delete":
		return routinesCommand(ctx, client, sub, rest)
	default:
		return fmt.Errorf("unknown routines subcommand %q\n%s", sub, routinesUsage())
	}
}

func routinesCommand(ctx context.Context, client cliConn, sub string, args []string) error {
	set := newFlagSet("routines " + sub)
	jsonOut := parseJSONFlag(set)
	space := set.String("space", "work", "space the routine belongs to")
	specFile := set.String("spec-file", "", "path to a routine spec JSON document")
	specStdin := set.Bool("spec-stdin", false, "read the routine spec JSON document from stdin")
	requestID := set.String("request-id", "", "idempotency request id")
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	request := protocol.Request{Space: *space}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	switch sub {
	case "list":
		if len(positional) != 0 {
			return errors.New("usage: sum routines list [--space SPACE] [--json]")
		}
		request.Command = "routine-list"
	case "create":
		if len(positional) != 0 {
			return errors.New("usage: sum routines create (--spec-file PATH | --spec-stdin) [--json]")
		}
		var raw []byte
		var err error
		if *specFile != "" {
			raw, err = os.ReadFile(*specFile)
			if err != nil {
				return err
			}
		} else if *specStdin {
			raw, err = io.ReadAll(io.LimitReader(cliStdin, 1<<20))
			if err != nil {
				return err
			}
		} else {
			return errors.New("routine create requires --spec-file or --spec-stdin")
		}
		var spec store.RoutineSpec
		if err = json.Unmarshal(raw, &spec, json.RejectUnknownMembers(true)); err != nil {
			return fmt.Errorf("routine spec is not valid: %w", err)
		}
		id := *requestID
		if id == "" {
			id, err = newCLIRequestID()
			if err != nil {
				return err
			}
			id = "cli-routine-create-" + id
		}
		request.Command = "routine-create"
		request.RoutineSpec = &spec
		request.RequestID = id
	case "inspect", "history":
		if len(positional) != 1 {
			return fmt.Errorf("usage: sum routines %s [--space SPACE] ROUTINE [--json]", sub)
		}
		request.Command = "routine-" + sub
		request.RoutineID = positional[0]
	case "preview":
		if len(positional) < 1 || len(positional) > 2 {
			return errors.New("usage: sum routines preview [--space SPACE] ROUTINE [COUNT] [--json]")
		}
		request.Command = "routine-preview"
		request.RoutineID = positional[0]
		if len(positional) == 2 {
			count, err := strconv.ParseInt(positional[1], 10, 64)
			if err != nil || count <= 0 {
				return errors.New("preview COUNT must be a positive integer")
			}
			request.Limit = count
		}
	case "enable", "pause", "resume", "delete":
		if len(positional) != 2 {
			return fmt.Errorf("usage: sum routines %s [--space SPACE] ROUTINE REVISION [--json]", sub)
		}
		revision, err := strconv.ParseInt(positional[1], 10, 64)
		if err != nil || revision <= 0 {
			return errors.New("REVISION must be the exact positive integer revision")
		}
		request.Command = "routine-" + sub
		request.RoutineID = positional[0]
		request.TargetRevision = revision
	case "run":
		if len(positional) != 1 {
			return errors.New("usage: sum routines run [--space SPACE] ROUTINE [--request-id ID] [--json]")
		}
		id := *requestID
		var err error
		if id == "" {
			id, err = newCLIRequestID()
			if err != nil {
				return err
			}
			id = "cli-routine-run-" + id
		}
		request.Command = "routine-run"
		request.RoutineID = positional[0]
		request.RequestID = id
	case "run-inspect":
		if len(positional) != 1 {
			return errors.New("usage: sum routines run-inspect [--space SPACE] RUN_ID [--json]")
		}
		runID, err := strconv.ParseInt(positional[0], 10, 64)
		if err != nil || runID <= 0 {
			return errors.New("RUN_ID must be a positive integer")
		}
		request.Command = "routine-run-inspect"
		request.RunID = runID
	}
	response, err := client.call(callCtx, request)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response)
	}
	return printRoutineResult(sub, response)
}

func printRoutineResult(sub string, response protocol.Response) error {
	switch sub {
	case "list":
		if len(response.RoutineViews) == 0 {
			fmt.Fprintln(cliStdout, "no routines")
			return nil
		}
		for _, view := range response.RoutineViews {
			fmt.Fprintf(cliStdout, "%s\t%s\t%s\trevision=%d\n", view.Routine.RoutineID, view.Routine.Name, view.Routine.State, view.Routine.CurrentRevision)
		}
	case "create":
		fmt.Fprintf(cliStdout, "routine created: %s revision %d\n", response.Routine.RoutineID, response.RoutineRevision.Revision)
	case "enable", "pause", "resume", "delete":
		fmt.Fprintf(cliStdout, "routine %s: %s\n", response.Routine.RoutineID, response.Routine.State)
	case "preview":
		for _, fire := range response.RoutinePreview {
			fmt.Fprintf(cliStdout, "fires %s UTC (%s)\n", fire.UTC, fire.Local)
		}
	case "run":
		fmt.Fprintf(cliStdout, "occurrence planned: %s run state follows in routine history\n", response.RoutineOccurrence.OccurrenceID)
	case "run-inspect":
		if response.RoutineRun != nil {
			fmt.Fprintf(cliStdout, "run %d: %s\n", response.RoutineRun.Run.RunID, response.RoutineRun.Run.State)
			for _, step := range response.RoutineRun.Steps {
				fmt.Fprintf(cliStdout, "  step %d %s: %s\n", step.StepIndex, step.StepID, step.State)
			}
		}
	case "inspect", "history":
		if response.RoutineView != nil {
			view := response.RoutineView
			fmt.Fprintf(cliStdout, "routine %s: %s revision %d\n", view.Routine.RoutineID, view.Routine.State, view.Routine.CurrentRevision)
			for _, occurrence := range view.Occurrences {
				fmt.Fprintf(cliStdout, "  occurrence %s: %s delivery=%s run=%d\n", occurrence.OccurrenceID, occurrence.State, occurrence.DeliveryState, occurrence.RunID)
			}
		}
	}
	return nil
}
