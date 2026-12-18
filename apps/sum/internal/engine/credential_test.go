package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The expected digests were produced by the TypeScript sidecar implementation
// in sidecar/policy.ts. Both sides of the engine boundary must agree on the
// canonical serialization byte-for-byte or the binding comparison fails closed.
func TestCredentialBindingParityWithSidecar(t *testing.T) {
	for _, tc := range []struct {
		account string
		digest  string
	}{
		{"acct-alpha", "49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1"},
		{"acct-bravo", "bd60eab99db13975b605a493339acd767dab1bb831201a239035a878ae2762be"},
		{"weird\"quote\\backslash", "75d62ce918cb36f4e77d39ce6e25d781f891bab7ebf4aa5e79d36f472f1baf5a"},
		{"ctrl\x01\x1ftab\t nl\n ü😀", "75fbb008e4212aa33259ce164a95ea0e0c09716ce8fad1d56d419a4bb926993d"},
		{"dots.within.value", "6a9e672ecb2a65c9fa1c70bedb5629a9d3b74fb80f9406b057324720625eab19"},
	} {
		if got := CredentialBindingSHA256(tc.account); got != tc.digest {
			t.Fatalf("binding digest for %q: got %s want %s", tc.account, got, tc.digest)
		}
	}
	if got := string(canonicalCredentialBinding("acct-alpha")); got != `{"accountId":"acct-alpha","type":"oauth"}` {
		t.Fatalf("canonical binding serialization: %q", got)
	}
}

func writeCredentialProfile(t *testing.T, accountID string) string {
	t.Helper()
	profile := t.TempDir()
	if err := os.Chmod(profile, 0700); err != nil {
		t.Fatal(err)
	}
	auth := `{"openai-codex":{"type":"oauth","access":"` + accountID + `-access","refresh":"` + accountID + `-refresh","expires":1734500000000,"accountId":"` + accountID + `"}}`
	if err := os.WriteFile(filepath.Join(profile, "auth.json"), []byte(auth), 0600); err != nil {
		t.Fatal(err)
	}
	return profile
}

func TestCredentialBindingForFileIgnoresVolatileTokenMaterial(t *testing.T) {
	profile := writeCredentialProfile(t, "acct-alpha")
	digest, err := CredentialBindingSHA256ForFile(filepath.Join(profile, "auth.json"), "openai-codex")
	if err != nil || digest != CredentialBindingSHA256("acct-alpha") {
		t.Fatalf("binding digest: %q %v", digest, err)
	}
	// Token refresh rotates access, refresh, and expires in place while the
	// account claim stays constant: the binding must survive it exactly.
	refreshed := `{"openai-codex":{"type":"oauth","access":"rotated-access","refresh":"rotated-refresh","expires":1799999999999,"accountId":"acct-alpha"}}`
	if err = os.WriteFile(filepath.Join(profile, "auth.json"), []byte(refreshed), 0600); err != nil {
		t.Fatal(err)
	}
	after, err := CredentialBindingSHA256ForFile(filepath.Join(profile, "auth.json"), "openai-codex")
	if err != nil || after != digest {
		t.Fatalf("token refresh changed the account binding: %q -> %q %v", digest, after, err)
	}
	// Signing into another account replaces the account claim: the binding changes.
	replaced := `{"openai-codex":{"type":"oauth","access":"other-access","refresh":"other-refresh","expires":1799999999999,"accountId":"acct-bravo"}}`
	if err = os.WriteFile(filepath.Join(profile, "auth.json"), []byte(replaced), 0600); err != nil {
		t.Fatal(err)
	}
	swapped, err := CredentialBindingSHA256ForFile(filepath.Join(profile, "auth.json"), "openai-codex")
	if err != nil || swapped == digest {
		t.Fatalf("account replacement did not change the binding: %q %v", swapped, err)
	}
}

func TestCredentialBindingForFileFailsClosed(t *testing.T) {
	profile := writeCredentialProfile(t, "acct-alpha")
	auth := filepath.Join(profile, "auth.json")
	if _, err := CredentialBindingSHA256ForFile(filepath.Join(profile, "missing.json"), "openai-codex"); err == nil {
		t.Fatal("missing credential file was resolvable")
	}
	if _, err := CredentialBindingSHA256ForFile(auth, "anthropic"); err == nil {
		t.Fatal("absent provider credential was resolvable")
	}
	for name, body := range map[string]string{
		"malformed":       `{`,
		"not a map":       `[]`,
		"api key entry":   `{"openai-codex":{"type":"api_key","key":"sk-test","env":{}}}`,
		"missing account": `{"openai-codex":{"type":"oauth","access":"a","refresh":"r","expires":1734500000000}}`,
		"empty account":   `{"openai-codex":{"type":"oauth","access":"a","refresh":"r","expires":1734500000000,"accountId":""}}`,
	} {
		if err := os.WriteFile(auth, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := CredentialBindingSHA256ForFile(auth, "openai-codex"); err == nil {
			t.Fatalf("%s credential was resolvable", name)
		}
	}
	if err := os.WriteFile(auth, []byte(`{"openai-codex":{"type":"oauth","access":"a","refresh":"r","expires":1,"accountId":"acct-alpha"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(auth, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := CredentialBindingSHA256ForFile(auth, "openai-codex"); err == nil {
		t.Fatal("group-readable credential file was resolvable")
	}
}

func synthesisPiTestBackend(profile, node, script string) *Pi {
	return &Pi{
		Node: node, Script: script, Profile: profile, Model: "gpt-6.1-terra",
		Provider: "openai-codex", Account: "opaque:test-account", Route: "included-allowance", Template: "gpt-6-1-terra-worker",
		CredentialSHA256: CredentialBindingSHA256("acct-alpha"),
	}
}

func synthesisPiAttempt() Attempt {
	return Attempt{ID: 1, Message: "Synthesize the brief", Execution: ExecutionIdentity{Provider: "openai-codex", Account: "opaque:test-account", Model: "gpt-6.1-terra", Route: "included-allowance", Template: "gpt-6-1-terra-worker"}}
}

// TestPiRefusesReplacedCredentialBeforeInference configures the binding for
// account A, replaces auth.json with account B's credential, and proves the
// dispatch fails closed before the sidecar process is even spawned.
func TestPiRefusesReplacedCredentialBeforeInference(t *testing.T) {
	profile := writeCredentialProfile(t, "acct-bravo")
	marker := filepath.Join(t.TempDir(), "spawned")
	node := filepath.Join(t.TempDir(), "fake-node")
	// A script that records any execution; the digest check must fire first.
	if err := os.WriteFile(node, []byte("#!/bin/sh\ntouch \""+marker+"\"\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	backend := synthesisPiTestBackend(profile, node, filepath.Join(profile, "sidecar.ts"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := backend.Dispatch(ctx, synthesisPiAttempt(), func(Event) (string, error) { return "", nil })
	if err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("replaced credential was not fail-closed: %v", err)
	}
	if errors.Is(err, ErrUncertain) {
		t.Fatalf("pre-inference refusal must be definitive, not uncertain: %v", err)
	}
	if _, statErr := os.Lstat(marker); !os.IsNotExist(statErr) {
		t.Fatal("inference sidecar was spawned despite the replaced credential")
	}
}

// TestPiAcceptsMatchingCredentialAndPassesBinding proves the positive path: a
// credential matching the configured binding reaches the sidecar, and the start
// request carries the exact execution binding the sidecar re-verifies.
func TestPiAcceptsMatchingCredentialAndPassesBinding(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal(err)
	}
	profile := writeCredentialProfile(t, "acct-alpha")
	capture := filepath.Join(t.TempDir(), "start.json")
	script := filepath.Join(profile, "sidecar.ts")
	source := `import {createInterface} from 'node:readline';
import {writeFileSync} from 'node:fs';
const send=(m)=>console.log(JSON.stringify(m));
createInterface({input:process.stdin}).on('line',line=>{const m=JSON.parse(line); if(m.type==='start'){writeFileSync('` + capture + `', JSON.stringify(m));send({type:'delta',text:'bound'});send({type:'finished',status:'completed'})}});
send({type:'ready',tools:['lookup_memory','propose_memory','list_routine_connections','save_routine_draft','preview_routine','inspect_routine','enable_routine','resume_routine','pause_routine','list_views','save_custom_view','inspect_view','delegate_task'],sessionId:'session-1'});`
	if err = os.WriteFile(script, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	backend := synthesisPiTestBackend(profile, node, script)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := backend.Dispatch(ctx, synthesisPiAttempt(), func(Event) (string, error) { return "", nil })
	if err != nil || out.Status != "completed" {
		t.Fatalf("matching credential did not dispatch: %+v %v", out, err)
	}
	body, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var start struct {
		Execution struct {
			Provider         string `json:"provider"`
			Account          string `json:"account"`
			Model            string `json:"model"`
			CredentialSHA256 string `json:"credential_sha256"`
		} `json:"execution"`
	}
	if err := json.Unmarshal(body, &start); err != nil {
		t.Fatal(err)
	}
	want := CredentialBindingSHA256("acct-alpha")
	if start.Execution.Provider != "openai-codex" || start.Execution.Account != "opaque:test-account" || start.Execution.Model != "gpt-6.1-terra" || start.Execution.CredentialSHA256 != want {
		t.Fatalf("start request carried %+v, want binding digest %s", start.Execution, want)
	}
}

// TestPiRefusedSidecarResponseIsDefinite proves the sidecar refusal path is a
// definitive pre-inference failure, never an uncertain outcome.
func TestPiRefusedSidecarResponseIsDefinite(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal(err)
	}
	profile := writeCredentialProfile(t, "acct-alpha")
	script := filepath.Join(profile, "sidecar.ts")
	source := `import {createInterface} from 'node:readline';
const send=(m)=>console.log(JSON.stringify(m));
createInterface({input:process.stdin}).on('line',line=>{const m=JSON.parse(line); if(m.type==='start')send({type:'refused'})});
send({type:'ready',tools:['lookup_memory','propose_memory','list_routine_connections','save_routine_draft','preview_routine','inspect_routine','enable_routine','resume_routine','pause_routine','list_views','save_custom_view','inspect_view','delegate_task'],sessionId:'session-1'});`
	if err = os.WriteFile(script, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	backend := synthesisPiTestBackend(profile, node, script)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = backend.Dispatch(ctx, synthesisPiAttempt(), func(Event) (string, error) { return "", nil })
	if err == nil || !strings.Contains(err.Error(), "refused") || errors.Is(err, ErrUncertain) {
		t.Fatalf("sidecar refusal was not a definitive failure: %v", err)
	}
}

// TestPiThreadTurnsDoNotRequireBinding proves ordinary non-synthesis turns
// carry no execution binding and never consult the credential digest.
func TestPiThreadTurnsDoNotRequireBinding(t *testing.T) {
	profile := t.TempDir()
	if err := os.Chmod(profile, 0700); err != nil {
		t.Fatal(err)
	}
	// No auth.json at all: thread turns must not consult the credential file.
	node := filepath.Join(t.TempDir(), "fake-node")
	if err := os.WriteFile(node, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	backend := synthesisPiTestBackend(profile, node, filepath.Join(profile, "sidecar.ts"))
	backend.CredentialSHA256 = ""
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := backend.Dispatch(ctx, Attempt{ID: 1, Message: "thread turn"}, func(Event) (string, error) { return "", nil })
	if err != nil && strings.Contains(err.Error(), "credential") {
		t.Fatalf("thread turn consulted the credential binding: %v", err)
	}
}
