package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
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

func testOpenAICodexJWT(t *testing.T, accountID string) string {
	t.Helper()
	header, err := json.Marshal(map[string]string{"alg": "none", "typ": "JWT"})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"https://api.openai.com/auth": map[string]string{"chatgpt_account_id": accountID}})
	if err != nil {
		t.Fatal(err)
	}
	encode := func(body []byte) string { return base64.RawURLEncoding.EncodeToString(body) }
	return encode(header) + "." + encode(payload) + ".signature"
}

func testCredentialDocument(t *testing.T, accountID, access string) []byte {
	t.Helper()
	if access == "" {
		access = testOpenAICodexJWT(t, accountID)
	}
	body, err := json.Marshal(map[string]any{
		"openai-codex": map[string]any{
			"type":      "oauth",
			"access":    access,
			"refresh":   accountID + "-refresh",
			"expires":   1734500000000,
			"accountId": accountID,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func writeCredentialProfile(t *testing.T, accountID string) string {
	t.Helper()
	profile := t.TempDir()
	if err := os.Chmod(profile, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "auth.json"), testCredentialDocument(t, accountID, ""), 0600); err != nil {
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
	refreshed := testCredentialDocument(t, "acct-alpha", testOpenAICodexJWT(t, "acct-alpha")+"-rotated")
	if err = os.WriteFile(filepath.Join(profile, "auth.json"), refreshed, 0600); err != nil {
		t.Fatal(err)
	}
	after, err := CredentialBindingSHA256ForFile(filepath.Join(profile, "auth.json"), "openai-codex")
	if err != nil || after != digest {
		t.Fatalf("token refresh changed the account binding: %q -> %q %v", digest, after, err)
	}
	// Signing into another account replaces the access-token account claim: the
	// binding changes even though only volatile-looking token material rotated.
	replaced := testCredentialDocument(t, "acct-bravo", "")
	if err = os.WriteFile(filepath.Join(profile, "auth.json"), replaced, 0600); err != nil {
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
	validAccess := testOpenAICodexJWT(t, "acct-alpha")
	credential := func(mutate func(map[string]any)) string {
		entry := map[string]any{"type": "oauth", "access": validAccess, "refresh": "refresh", "expires": 1734500000000, "accountId": "acct-alpha"}
		mutate(entry)
		body, err := json.Marshal(map[string]any{"openai-codex": entry})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for name, body := range map[string]string{
		"malformed":      `{`,
		"not a map":      `[]`,
		"api key entry":  `{"openai-codex":{"type":"api_key","key":"sk-test","env":{}}}`,
		"missing access": credential(func(entry map[string]any) { delete(entry, "access") }),
		"empty access": credential(func(entry map[string]any) {
			entry["access"] = ""
		}),
		"invalid access jwt": credential(func(entry map[string]any) {
			entry["access"] = "not-a-jwt"
		}),
		"access jwt without account": credential(func(entry map[string]any) {
			header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
			payload := base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{}}`))
			entry["access"] = header + "." + payload + ".signature"
		}),
		"missing refresh": credential(func(entry map[string]any) { delete(entry, "refresh") }),
		"empty refresh": credential(func(entry map[string]any) {
			entry["refresh"] = ""
		}),
		"missing expires": credential(func(entry map[string]any) { delete(entry, "expires") }),
		"nonnumeric expires": credential(func(entry map[string]any) {
			entry["expires"] = "1734500000000"
		}),
		"stored and token account mismatch": credential(func(entry map[string]any) {
			entry["access"] = testOpenAICodexJWT(t, "acct-bravo")
		}),
		"empty stored account": credential(func(entry map[string]any) {
			entry["accountId"] = ""
		}),
	} {
		if err := os.WriteFile(auth, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := CredentialBindingSHA256ForFile(auth, "openai-codex"); err == nil {
			t.Fatalf("%s credential was resolvable", name)
		}
	}

	// accountId is corroborating evidence, not required evidence: the verified
	// access-token claim alone is the canonical identity.
	withoutStoredAccount := credential(func(entry map[string]any) { delete(entry, "accountId") })
	if err := os.WriteFile(auth, []byte(withoutStoredAccount), 0600); err != nil {
		t.Fatal(err)
	}
	if digest, err := CredentialBindingSHA256ForFile(auth, "openai-codex"); err != nil || digest != CredentialBindingSHA256("acct-alpha") {
		t.Fatalf("JWT-only account credential was not resolvable: %q %v", digest, err)
	}

	if err := os.Chmod(auth, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := CredentialBindingSHA256ForFile(auth, "openai-codex"); err == nil {
		t.Fatal("group-readable credential file was resolvable")
	}
	if err := os.Chmod(auth, 0600); err != nil {
		t.Fatal(err)
	}

	oversized := strings.Repeat(" ", credentialFileLimit+1)
	if err := os.WriteFile(auth, []byte(oversized), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := CredentialBindingSHA256ForFile(auth, "openai-codex"); err == nil {
		t.Fatal("oversized credential file was resolvable")
	}

	target := filepath.Join(profile, "target.json")
	if err := os.WriteFile(target, testCredentialDocument(t, "acct-alpha", ""), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(auth); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, auth); err != nil {
		t.Fatal(err)
	}
	if _, err := CredentialBindingSHA256ForFile(auth, "openai-codex"); err == nil {
		t.Fatal("symlinked credential file was resolvable")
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
	if err := exectest.WriteFile(node, []byte("#!/bin/sh\ntouch \""+marker+"\"\nexit 0\n"), 0700); err != nil {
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
	if err := exectest.WriteFile(node, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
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

func shellQuoteForTest(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// TestPiSidecarRejectsPostPreflightCredentialSwapBeforeInference replaces
// auth.json in the tiny window after Go's preflight but before the real
// sidecar process executes. The sidecar must perform its own private validation
// at the start boundary and refuse before any ModelRuntime/inference path. The
// preload marks any provider transport attempt, proving the refusal is not
// merely an inference error after credential use.
func TestPiSidecarRejectsPostPreflightCredentialSwapBeforeInference(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal(err)
	}
	sidecar, err := filepath.Abs(filepath.Join("..", "..", "sidecar", "main.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(filepath.Dir(sidecar), "node_modules")); err != nil {
		t.Skip("sidecar dependencies are not installed")
	}
	profile := writeCredentialProfile(t, "acct-alpha")
	fixture := t.TempDir()
	marker := filepath.Join(fixture, "inference-marker")
	preload := filepath.Join(fixture, "no-inference.mjs")
	preloadSource := `import {writeFileSync} from 'node:fs';
globalThis.WebSocket = class { constructor() { throw new Error('WebSocket disabled'); } };
globalThis.fetch = async () => {
  writeFileSync(process.env.SUM_INFERENCE_MARKER, 'provider transport reached');
  throw new Error('provider transport reached');
};
`
	if err = os.WriteFile(preload, []byte(preloadSource), 0600); err != nil {
		t.Fatal(err)
	}
	auth := filepath.Join(profile, "auth.json")
	replacement := string(testCredentialDocument(t, "acct-bravo", "")) + "\n"
	wrapper := filepath.Join(fixture, "node-wrapper")
	wrapperSource := "#!/bin/sh\ncat > " + shellQuoteForTest(auth) + " <<'EOF'\n" + replacement + "EOF\nchmod 600 " + shellQuoteForTest(auth) + "\nexport SUM_INFERENCE_MARKER=" + shellQuoteForTest(marker) + "\nexport NODE_OPTIONS=" + shellQuoteForTest("--import "+preload) + "\nexec " + shellQuoteForTest(node) + " \"$@\"\n"
	if err = exectest.WriteFile(wrapper, []byte(wrapperSource), 0700); err != nil {
		t.Fatal(err)
	}
	backend := synthesisPiTestBackend(profile, wrapper, sidecar)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = backend.Dispatch(ctx, synthesisPiAttempt(), func(Event) (string, error) { return "", nil })
	if err == nil || !strings.Contains(err.Error(), "refused") || errors.Is(err, ErrUncertain) {
		t.Fatalf("post-preflight credential replacement was not a definitive refusal: %v", err)
	}
	if _, statErr := os.Lstat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("provider transport was reached after the post-preflight replacement: %v", statErr)
	}
}

// TestPiSidecarDoesNotInitializeRuntimeForPostPreflightMissingCredential is
// the ordering half of the post-preflight race. File-backed pi auth storage
// creates auth.json merely when ModelRuntime initializes. Moving the admitted
// file aside after Go preflight must therefore produce a refusal while leaving
// auth.json absent: re-creating it would prove that a file-backed runtime was
// initialized before the sidecar's validation boundary.
func TestPiSidecarDoesNotInitializeRuntimeForPostPreflightMissingCredential(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not available")
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal(err)
	}
	sidecar, err := filepath.Abs(filepath.Join("..", "..", "sidecar", "main.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(filepath.Dir(sidecar), "node_modules")); err != nil {
		t.Skip("sidecar dependencies are not installed")
	}
	profile := writeCredentialProfile(t, "acct-alpha")
	fixture := t.TempDir()
	marker := filepath.Join(fixture, "inference-marker")
	preload := filepath.Join(fixture, "no-inference.mjs")
	preloadSource := `import {writeFileSync} from 'node:fs';
globalThis.WebSocket = class { constructor() { throw new Error('WebSocket disabled'); } };
globalThis.fetch = async () => {
  writeFileSync(process.env.SUM_INFERENCE_MARKER, 'provider transport reached');
  throw new Error('provider transport reached');
};
`
	if err = os.WriteFile(preload, []byte(preloadSource), 0600); err != nil {
		t.Fatal(err)
	}
	auth := filepath.Join(profile, "auth.json")
	moved := filepath.Join(profile, "auth-preflight.json")
	wrapper := filepath.Join(fixture, "node-wrapper")
	wrapperSource := "#!/bin/sh\nmv " + shellQuoteForTest(auth) + " " + shellQuoteForTest(moved) + "\nexport SUM_INFERENCE_MARKER=" + shellQuoteForTest(marker) + "\nexport NODE_OPTIONS=" + shellQuoteForTest("--import "+preload) + "\nexec " + shellQuoteForTest(node) + " \"$@\"\n"
	if err = exectest.WriteFile(wrapper, []byte(wrapperSource), 0700); err != nil {
		t.Fatal(err)
	}
	backend := synthesisPiTestBackend(profile, wrapper, sidecar)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = backend.Dispatch(ctx, synthesisPiAttempt(), func(Event) (string, error) { return "", nil })
	if err == nil || !strings.Contains(err.Error(), "refused") || errors.Is(err, ErrUncertain) {
		t.Fatalf("post-preflight missing credential was not a definitive refusal: %v", err)
	}
	if _, statErr := os.Lstat(auth); !os.IsNotExist(statErr) {
		t.Fatalf("auth.json was recreated before validation, proving file-backed runtime initialization: %v", statErr)
	}
	if _, statErr := os.Lstat(moved); statErr != nil {
		t.Fatalf("preflight credential moved aside by the race probe is missing: %v", statErr)
	}
	if _, statErr := os.Lstat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("provider transport was reached after the post-preflight removal: %v", statErr)
	}
}
