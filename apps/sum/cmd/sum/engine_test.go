package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedEngineProfileRequiresPrivateOwnedFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := privateDirectory(dir); err != nil {
		t.Fatal(err)
	}
	auth := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(auth, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privateFile(auth); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(auth, 0644); err != nil {
		t.Fatal(err)
	}
	if err := privateFile(auth); err == nil {
		t.Fatal("public credential file accepted")
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := privateDirectory(dir); err == nil {
		t.Fatal("public profile directory accepted")
	}
}

func TestApprovedEngineModelNameStaysAName(t *testing.T) {
	if !validModel("gpt-6.1-terra") {
		t.Fatal("catalog model rejected")
	}
	for _, name := range []string{"", "../model", "model/name", "model\nother"} {
		if validModel(name) {
			t.Fatalf("unsafe model name accepted: %q", name)
		}
	}
}

func writeExecutionProfile(t *testing.T, body string) string {
	t.Helper()
	profile := t.TempDir()
	if err := os.Chmod(profile, 0700); err != nil {
		t.Fatal(err)
	}
	if body != "" {
		if err := os.WriteFile(filepath.Join(profile, "execution.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return profile
}

const validExecutionJSON = `{"provider":"openai-codex","account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1"}`

func TestExecutionIdentityStrictLoading(t *testing.T) {
	valid, err := engineExecutionIdentity(writeExecutionProfile(t, validExecutionJSON))
	if err != nil {
		t.Fatalf("valid execution identity refused: %v", err)
	}
	if valid.Provider != "openai-codex" || valid.Account != "opaque:test-account" || valid.Model != "gpt-6.1-terra" || valid.Route != "included-allowance" || valid.Template != "gpt-6-1-terra-worker" || valid.CredentialSHA256 != "49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1" {
		t.Fatalf("valid execution identity misread: %+v", valid)
	}
	absent, err := engineExecutionIdentity(writeExecutionProfile(t, ""))
	if err != nil || absent != (engineExecutionConfig{}) {
		t.Fatalf("absent execution identity must stay unconfigured: %+v %v", absent, err)
	}
	for name, mutate := range map[string]func(string) string{
		"unknown field": func(v string) string { return v[:len(v)-1] + `,"injected":true}` },
		"omitted provider": func(v string) string {
			return `{"account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1"}`
		},
		"omitted model": func(v string) string {
			return `{"provider":"openai-codex","account":"opaque:test-account","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1"}`
		},
		"omitted digest": func(v string) string {
			return `{"provider":"openai-codex","account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker"}`
		},
		"uppercase digest": func(v string) string {
			return `{"provider":"openai-codex","account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941EE8B4D51DEA1852DA3D0DD96E932B123B555C89162927761B9516C875C1"}`
		},
		"short digest": func(v string) string {
			return `{"provider":"openai-codex","account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8"}`
		},
		"foreign provider": func(v string) string {
			return `{"provider":"anthropic","account":"opaque:test-account","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1"}`
		},
		"malformed":    func(v string) string { return `{` },
		"empty object": func(v string) string { return `{}` },
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := engineExecutionIdentity(writeExecutionProfile(t, mutate(validExecutionJSON))); err == nil {
				t.Fatalf("%s execution identity was accepted", name)
			}
		})
	}
}

func TestExecutionIdentityOversizedInputIsRejectedBeforeAllocation(t *testing.T) {
	// A 4097+ byte file must be refused from a bounded descriptor read. The
	// padding is a trailing JSON whitespace tail after a valid document, so the
	// size check — not the parser — is what rejects it.
	padding := make([]byte, 4097)
	for index := range padding {
		padding[index] = ' '
	}
	oversized := validExecutionJSON + string(padding)
	if len(oversized) <= 4096 {
		t.Fatal("test input is not oversized")
	}
	if _, err := engineExecutionIdentity(writeExecutionProfile(t, oversized)); err == nil {
		t.Fatal("oversized execution identity was accepted")
	}
}

func TestExecutionIdentityRejectsSecretShapedAccounts(t *testing.T) {
	for _, account := range []string{
		"sk-proj-abc123",
		"sk-ant-abc123",
		"ghp_abcdefghijklmnop",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk",
		"account with spaces",
		"account\twith\ttabs",
		"account\nwith\nnewlines",
		"",
	} {
		if validExecutionAccount(account) {
			t.Fatalf("secret-shaped or malformed account accepted: %q", account)
		}
	}
	for _, account := range []string{"opaque:test-account", "user@example.com", "acct-alpha", "redacted:rotated:evidence"} {
		if !validExecutionAccount(account) {
			t.Fatalf("valid non-secret account evidence refused: %q", account)
		}
	}
	for _, account := range []string{"sk-live-test", "ghp_token", "a.b.c"} {
		body := `{"provider":"openai-codex","account":"` + account + `","model":"gpt-6.1-terra","route":"included-allowance","template":"gpt-6-1-terra-worker","credential_sha256":"49941ee8b4d51dea1852da3d0dd96e932b123b555c89162927761b9516c875c1"}`
		if _, err := engineExecutionIdentity(writeExecutionProfile(t, body)); err == nil {
			t.Fatalf("secret-shaped account %q was accepted in execution identity", account)
		}
	}
}

func TestExecutionIdentitySymlinkAndGroupReadableAreRefused(t *testing.T) {
	profile := writeExecutionProfile(t, validExecutionJSON)
	path := filepath.Join(profile, "execution.json")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := engineExecutionIdentity(profile); err == nil {
		t.Fatal("group-readable execution identity was accepted")
	}
	linked := writeExecutionProfile(t, "")
	target := filepath.Join(t.TempDir(), "execution-target.json")
	if err := os.WriteFile(target, []byte(validExecutionJSON), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(linked, "execution.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := engineExecutionIdentity(linked); err == nil {
		t.Fatal("symlinked execution identity was accepted")
	}
}
