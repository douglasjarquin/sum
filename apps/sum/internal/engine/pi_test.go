package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestApprovedPiBridgeForwardsToolReceiptAndStreaming(t *testing.T) {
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
	script := filepath.Join(root, "sidecar.ts")
	source := `import {createInterface} from 'node:readline';
const send=(m)=>console.log(JSON.stringify(m)); let step=0;
createInterface({input:process.stdin}).on('line',line=>{const m=JSON.parse(line); if(step++===0 && m.type==='start'){send({type:'tool_call',name:'lookup_memory',callId:'call-1',params:{name:'preferences'}})} else if(m.type==='tool_result' && m.text==='{"found":false}'){send({type:'delta',text:'No preference is saved.'});send({type:'finished',status:'completed'})} else {send({type:'error'})}});
send({type:'ready',tools:['lookup_memory','propose_memory','list_routine_connections','save_routine_draft','preview_routine','inspect_routine','enable_routine','resume_routine','pause_routine','list_views','save_custom_view','inspect_view','delegate_task'],sessionId:'session-1'});`
	if err = os.WriteFile(script, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	backend := &Pi{Node: node, Script: script, Profile: root, Model: "gpt-6.1-terra"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var observed []Event
	out, err := backend.Dispatch(ctx, Attempt{ID: 1, ThreadID: "thread-1", Message: "Summarize my preferences"}, func(event Event) (string, error) {
		observed = append(observed, event)
		if event.Kind == "tool_call" {
			var input struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(event.ToolInput, &input); err != nil || input.Name != "preferences" || event.ToolCallID != "call-1" {
				t.Fatalf("tool event: %+v %v", event, err)
			}
			return `{"found":false}`, nil
		}
		return "", nil
	})
	if err != nil || out.Status != "completed" || len(observed) != 3 || observed[0].Kind != "session" || observed[0].Text != "session-1" || observed[2].Text != "No preference is saved." {
		t.Fatalf("outcome: %+v events: %+v error: %v", out, observed, err)
	}
}

func TestApprovedPiBridgeCancelsActiveAttempt(t *testing.T) {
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
	script := filepath.Join(root, "sidecar.ts")
	source := `import {createInterface} from 'node:readline'; const send=(m)=>console.log(JSON.stringify(m)); createInterface({input:process.stdin}).on('line',line=>{const m=JSON.parse(line); if(m.type==='start')send({type:'delta',text:'Working'}); if(m.type==='cancel')send({type:'finished',status:'canceled'})}); send({type:'ready',tools:['lookup_memory','propose_memory','list_routine_connections','save_routine_draft','preview_routine','inspect_routine','enable_routine','resume_routine','pause_routine','list_views','save_custom_view','inspect_view','delegate_task'],sessionId:'session-1'});`
	if err = os.WriteFile(script, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	backend := &Pi{Node: node, Script: script, Profile: root, Model: "gpt-6.1-terra"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		out, err := backend.Dispatch(ctx, Attempt{ID: 1, Message: "Inspect the build"}, func(event Event) (string, error) {
			if event.Kind == "delta" {
				got <- backend.Cancel(ctx, Attempt{ID: 1})
			}
			return "", nil
		})
		if err != nil || out.Status != "canceled" {
			got <- errorsForTest(out, err)
		}
	}()
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	<-done
	select {
	case err := <-got:
		t.Fatal(err)
	default:
	}
}
func errorsForTest(out Outcome, err error) error { return fmt.Errorf("outcome %+v: %v", out, err) }

func TestPiAcceptsRealSidecarRoutineToolBoundary(t *testing.T) {
	if _, err := os.Stat(filepath.Join("..", "..", "sidecar", "node_modules", "@earendil-works", "pi-coding-agent")); err != nil {
		t.Skip("sidecar dependencies are not installed")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "sidecar", "main.ts"))
	if err != nil {
		t.Fatal(err)
	}
	profile := t.TempDir()
	if err = os.Chmod(profile, 0700); err != nil {
		t.Fatal(err)
	}
	backend := &Pi{Node: node, Script: script, Profile: profile, Model: "gpt-6.1-terra"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sawSession := false
	_, err = backend.Dispatch(ctx, Attempt{ID: 1, Message: "Do not answer"}, func(event Event) (string, error) {
		if event.Kind == "session" {
			sawSession = true
			return "", fmt.Errorf("stop after the real sidecar boundary was accepted")
		}
		return "", nil
	})
	if err == nil || !sawSession {
		t.Fatalf("real sidecar boundary accepted=%v err=%v", sawSession, err)
	}
}
