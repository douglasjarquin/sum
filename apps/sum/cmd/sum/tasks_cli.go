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
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func tasksUsage() string {
	return `sum tasks - inspect and operate user-visible worker tasks

usage:
  sum tasks board [--space SPACE] [--json]
  sum tasks create [--space SPACE] --policy on-request|when-ready [--request-id ID] TITLE... [--json]
  sum tasks inspect [--space SPACE] TASK [--json]
  sum tasks queue|start|park|resume|cancel [--space SPACE] TASK --expected-revision N [--json]
  sum tasks close [--space SPACE] TASK AUTHORITY EVIDENCE... --expected-revision N [--json]
  sum tasks record-turn [--space SPACE] TASK INTENT KIND (--text TEXT | --text-stdin) [--artifact-host HOST --artifact-path PATH] [--request-id ID] [--json]
  sum tasks link-factory [--space SPACE] TASK OWNER/REPO ISSUE [--json]

Lifecycle mutations require the exact displayed --expected-revision.
record-turn is idempotent for a reused --request-id.
link-factory is an explicit one-time operator assertion.`
}

func runTasks(runtimeDir string, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprintln(cliStdout, tasksUsage())
		return nil
	}
	client := cliConn{socket: filepath.Join(runtimeDir, "host.sock")}
	ctx := context.Background()
	sub := args[0]
	switch sub {
	case "board", "create", "inspect", "queue", "start", "park", "resume", "cancel", "close", "record-turn", "link-factory":
		return tasksCommand(ctx, client, sub, args[1:])
	default:
		return fmt.Errorf("unknown tasks subcommand %q\n%s", sub, tasksUsage())
	}
}

func positiveID(value, label string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", label)
	}
	return id, nil
}

func cliRequestID(prefix, supplied string) (string, error) {
	if supplied != "" {
		return supplied, nil
	}
	id, err := newCLIRequestID()
	if err != nil {
		return "", err
	}
	return prefix + id, nil
}

func tasksCommand(ctx context.Context, client cliConn, sub string, args []string) error {
	set := newFlagSet("tasks " + sub)
	jsonOut := parseJSONFlag(set)
	space := set.String("space", "work", "space the task belongs to")
	requestID := set.String("request-id", "", "idempotency request id")
	expectedRevision := set.Int64("expected-revision", 0, "exact task revision expected for a mutation")
	policy := set.String("policy", "on-request", "task activation policy: on-request or when-ready")
	text := set.String("text", "", "turn report text")
	textStdin := set.Bool("text-stdin", false, "read turn report text from stdin")
	artifactHost := set.String("artifact-host", "", "artifact host identity")
	artifactPath := set.String("artifact-path", "", "artifact path")
	positional, err := parseInterspersed(set, args)
	if err != nil {
		return flagHelpError(err)
	}
	request := protocol.Request{Space: *space, ExpectedRevision: *expectedRevision}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	switch sub {
	case "board":
		if len(positional) != 0 {
			return errors.New("usage: sum tasks board [--space SPACE] [--json]")
		}
		request.Command = "board"
	case "create":
		if len(positional) == 0 {
			return errors.New("usage: sum tasks create [--space SPACE] --policy on-request|when-ready TITLE... [--json]")
		}
		id, err := cliRequestID("cli-task-create-", *requestID)
		if err != nil {
			return err
		}
		request.Command = "create-task"
		request.RequestID = id
		request.Policy = *policy
		request.Text = strings.Join(positional, " ")
	case "inspect":
		if len(positional) != 1 {
			return errors.New("usage: sum tasks inspect [--space SPACE] TASK [--json]")
		}
		id, err := positiveID(positional[0], "TASK")
		if err != nil {
			return err
		}
		request.Command = "inspect-task"
		request.TaskID = id
	case "queue", "start", "park", "resume", "cancel":
		if *expectedRevision <= 0 {
			return fmt.Errorf("sum tasks %s requires the exact displayed --expected-revision", sub)
		}
		if len(positional) != 1 {
			return fmt.Errorf("usage: sum tasks %s [--space SPACE] TASK --expected-revision N [--json]", sub)
		}
		id, err := positiveID(positional[0], "TASK")
		if err != nil {
			return err
		}
		request.Command = sub + "-task"
		request.TaskID = id
		if request.RequestID == "" {
			id, err := cliRequestID("cli-task-"+sub+"-", *requestID)
			if err != nil {
				return err
			}
			request.RequestID = id
		}
	case "close":
		if *expectedRevision <= 0 {
			return errors.New("sum tasks close requires the exact displayed --expected-revision")
		}
		if len(positional) < 3 {
			return errors.New("usage: sum tasks close [--space SPACE] TASK AUTHORITY EVIDENCE... --expected-revision N [--json]")
		}
		id, err := positiveID(positional[0], "TASK")
		if err != nil {
			return err
		}
		request.Command = "close-task"
		request.TaskID = id
		request.Authority = positional[1]
		request.Text = strings.Join(positional[2:], " ")
		if request.RequestID == "" {
			requestID, err := cliRequestID("cli-task-close-", *requestID)
			if err != nil {
				return err
			}
			request.RequestID = requestID
		}
	case "record-turn":
		if len(positional) != 3 {
			return errors.New("usage: sum tasks record-turn [--space SPACE] TASK INTENT KIND (--text TEXT | --text-stdin) [--json]")
		}
		taskID, err := positiveID(positional[0], "TASK")
		if err != nil {
			return err
		}
		intentID, err := positiveID(positional[1], "INTENT")
		if err != nil {
			return err
		}
		content := *text
		if *textStdin {
			raw, err := io.ReadAll(io.LimitReader(cliStdin, 1024*1024))
			if err != nil {
				return err
			}
			content = string(raw)
		}
		if strings.TrimSpace(content) == "" || (*text != "" && *textStdin) {
			return errors.New("record-turn requires exactly one of --text or --text-stdin")
		}
		if (*artifactHost == "") != (*artifactPath == "") {
			return errors.New("--artifact-host and --artifact-path must be paired")
		}
		id, err := cliRequestID("cli-task-turn-", *requestID)
		if err != nil {
			return err
		}
		request.Command = "record-turn"
		request.TaskID = taskID
		request.AttemptID = intentID
		request.Kind = positional[2]
		request.Text = content
		request.ArtifactHost = *artifactHost
		request.ArtifactPath = *artifactPath
		request.RequestID = id
	case "link-factory":
		if len(positional) != 3 {
			return errors.New("usage: sum tasks link-factory [--space SPACE] TASK OWNER/REPO ISSUE [--json]")
		}
		taskID, err := positiveID(positional[0], "TASK")
		if err != nil {
			return err
		}
		issue, err := positiveID(positional[2], "ISSUE")
		if err != nil {
			return err
		}
		if !strings.Contains(positional[1], "/") {
			return errors.New("OWNER/REPO must name an explicit repository")
		}
		request.Command = "link-factory"
		request.TaskID = taskID
		request.Repo = positional[1]
		request.Issue = issue
	}
	response, err := client.call(callCtx, request)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response)
	}
	return printTaskResult(sub, response)
}

func printTaskResult(sub string, response protocol.Response) error {
	switch sub {
	case "board":
		if response.Board == nil {
			return errors.New("host returned no board")
		}
		printed := false
		lanes := []struct {
			name  string
			tasks []store.WorkTask
		}{{"waiting", response.Board.Waiting}, {"backlog", response.Board.Backlog}, {"queued", response.Board.Queued}, {"working", response.Board.Working}, {"done", response.Board.Done}, {"history", response.Board.History}}
		for _, lane := range lanes {
			for _, task := range lane.tasks {
				printed = true
				fmt.Fprintf(cliStdout, "%d\t%s\t%s\t%s\trevision=%d\t%s\n", task.ID, lane.name, task.Lifecycle, task.Activity, task.Revision, task.Title)
			}
		}
		if !printed {
			fmt.Fprintln(cliStdout, "no tasks")
		}
	case "create", "inspect", "queue", "start", "park", "resume", "cancel", "close", "record-turn", "link-factory":
		if response.Task == nil {
			return errors.New("host returned no task")
		}
		fmt.Fprintf(cliStdout, "task %d: %s/%s revision %d", response.Task.ID, response.Task.Lifecycle, response.Task.Activity, response.Task.Revision)
		if response.Task.Writer != nil && response.Task.Writer.Address != "" {
			fmt.Fprintf(cliStdout, " writer=%s", response.Task.Writer.Address)
		}
		fmt.Fprintln(cliStdout)
	}
	return nil
}

func resultsUsage() string {
	return `sum results - submit and inspect immutable worker evidence

usage:
  sum results list [--space SPACE] [--json]
  sum results inspect [--space SPACE] RESULT [--json]
  sum results export [--space SPACE] RESULT [--json]
  sum results add [--space SPACE] (--input-file PATH | --input-stdin) [--request-id ID] [--json]

The add input is a JSON ResultInput object. Required fields are kind, content,
and origin. Supported kinds are text, markdown, diff, checks, source_ref, and file.
Optional provenance fields include task_id, attempt_id, work_intent_id,
evidence_class, checks, source_refs, produced_by, produced_at, candidate_sha,
artifact_host, and artifact_path. Worker-attempt ownership is fail-closed.
A worker_report (the default evidence class) must carry a positive task_id and
work_intent_id belonging to a real worker attempt in the space; independent
evidence must use an explicit non-worker class (operator_report,
checked_evidence, or published_change).
A reused --request-id returns the original immutable result.`
}

func runResults(runtimeDir string, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprintln(cliStdout, resultsUsage())
		return nil
	}
	client := cliConn{socket: filepath.Join(runtimeDir, "host.sock")}
	ctx := context.Background()
	sub := args[0]
	switch sub {
	case "list", "inspect", "export", "add":
		return resultsCommand(ctx, client, sub, args[1:])
	default:
		return fmt.Errorf("unknown results subcommand %q\n%s", sub, resultsUsage())
	}
}

func resultsCommand(ctx context.Context, client cliConn, sub string, args []string) error {
	set := newFlagSet("results " + sub)
	jsonOut := parseJSONFlag(set)
	space := set.String("space", "work", "space the result belongs to")
	requestID := set.String("request-id", "", "idempotency request id")
	inputFile := set.String("input-file", "", "path to a ResultInput JSON document")
	inputStdin := set.Bool("input-stdin", false, "read a ResultInput JSON document from stdin")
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
			return errors.New("usage: sum results list [--space SPACE] [--json]")
		}
		request.Command = "list-results"
	case "inspect", "export":
		if len(positional) != 1 {
			return fmt.Errorf("usage: sum results %s [--space SPACE] RESULT [--json]", sub)
		}
		id, err := positiveID(positional[0], "RESULT")
		if err != nil {
			return err
		}
		request.Command = sub + "-result"
		request.ResultID = id
	case "add":
		if len(positional) != 0 || (*inputFile == "") == (!*inputStdin) {
			return errors.New("usage: sum results add [--space SPACE] (--input-file PATH | --input-stdin) [--request-id ID] [--json]")
		}
		var raw []byte
		var err error
		if *inputFile != "" {
			file, openErr := os.Open(*inputFile)
			if openErr != nil {
				return openErr
			}
			raw, err = io.ReadAll(io.LimitReader(file, 1024*1024+1))
			closeErr := file.Close()
			if err == nil {
				err = closeErr
			}
			if err == nil && len(raw) > 1024*1024 {
				err = errors.New("result input is too large")
			}
		} else {
			raw, err = io.ReadAll(io.LimitReader(cliStdin, 1024*1024+1))
			if err == nil && len(raw) > 1024*1024 {
				err = errors.New("result input is too large")
			}
		}
		if err != nil {
			return err
		}
		var input store.ResultInput
		if err = json.Unmarshal(raw, &input, json.RejectUnknownMembers(true)); err != nil {
			return fmt.Errorf("result input is not valid: %w", err)
		}
		id, err := cliRequestID("cli-result-add-", *requestID)
		if err != nil {
			return err
		}
		request.Command = "add-result"
		request.RequestID = id
		request.ResultInput = &input
	}
	response, err := client.call(callCtx, request)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printRedactedJSON(response)
	}
	return printResultCLIResult(sub, response)
}

func printResultCLIResult(sub string, response protocol.Response) error {
	switch sub {
	case "list":
		if len(response.Results) == 0 {
			fmt.Fprintln(cliStdout, "no results")
			return nil
		}
		for _, result := range response.Results {
			fmt.Fprintf(cliStdout, "%d\t%s\t%s\ttask=%d\tintent=%d\t%s\n", result.ID, result.Kind, result.EvidenceClass, result.TaskID, result.WorkIntentID, result.Origin)
		}
	case "add":
		if response.Result == nil {
			return errors.New("host returned no result")
		}
		fmt.Fprintf(cliStdout, "result %d: %s revision %d\n", response.Result.ID, response.Result.Kind, response.Result.Revision)
	case "inspect":
		if response.ResultInspection == nil {
			return errors.New("host returned no result inspection")
		}
		fmt.Fprintf(cliStdout, "result %d: %s revision %d\n", response.ResultInspection.Result.ID, response.ResultInspection.Result.Kind, response.ResultInspection.Result.Revision)
		fmt.Fprintln(cliStdout, response.ResultInspection.Result.Content)
	case "export":
		if response.ResultExport == nil {
			return errors.New("host returned no result export")
		}
		fmt.Fprintf(cliStdout, "result %d export: %s\n", response.ResultExport.Result.ID, response.ResultExport.Result.Kind)
		fmt.Fprintln(cliStdout, response.ResultExport.Text)
	}
	return nil
}
