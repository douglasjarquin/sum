package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestApprovedCancelDuringSessionAttachmentDoesNotStartPrompt(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "prompt-started")
	script := filepath.Join(root, "sidecar.ts")
	source := `import {createInterface} from 'node:readline'; import {writeFileSync} from 'node:fs'; createInterface({input:process.stdin}).on('line',()=>writeFileSync(` + strconv.Quote(marker) + `, 'started')); console.log(JSON.stringify({type:'ready',tools:['lookup_memory','propose_memory','list_routine_connections','save_routine_draft','preview_routine','inspect_routine','enable_routine','resume_routine','pause_routine','list_views','save_custom_view','inspect_view','delegate_task'],sessionId:'session-1'}));`
	if err = os.WriteFile(script, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	deadline, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(deadline)
	defer cancel()
	p := &Pi{Node: node, Script: script, Profile: root, Model: "gpt-6.1-terra"}
	result, err := p.Dispatch(ctx, Attempt{ID: 1, Message: "Inspect the build"}, func(event Event) (string, error) { cancel(); return "", context.Canceled })
	if err != nil || result.Status != "canceled" {
		t.Fatalf("startup cancellation: %+v %v", result, err)
	}
	if _, err = os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("prompt started: %v", err)
	}
}
