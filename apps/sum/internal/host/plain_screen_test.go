package host

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPollScreenTreatsReadOutputAsPlainTerminalText(t *testing.T) {
	t.Parallel()
	inner := "fake settled output"
	payload, err := json.Marshal(map[string]string{"text": inner})
	if err != nil {
		t.Fatal(err)
	}
	literal := string(payload)
	launcher := &scriptedLauncher{known: true, status: "idle", screen: literal}
	h := &Host{}
	h.SetScreenTiming(time.Millisecond, 50*time.Millisecond)
	_, text, err := h.pollScreen(context.Background(), launcher, "t3", screenReady)
	if err != nil {
		t.Fatal(err)
	}
	if text != literal {
		t.Fatalf("literal worker screen was decoded again: got %q want %q", text, literal)
	}
}

func TestDirectoryTrustDoesNotDecodeLiteralJSONScreen(t *testing.T) {
	t.Parallel()
	cwd := t.TempDir()
	inner := "Workspace trust\n" + cwd + "\nYes, trust this directory y"
	payload, err := json.Marshal(map[string]string{"text": inner, "note": "password"})
	if err != nil {
		t.Fatal(err)
	}
	launcher := &scriptedLauncher{known: true, status: "idle", screen: string(payload)}
	h := &Host{}
	h.SetScreenTiming(time.Millisecond, 50*time.Millisecond)
	confirmed, err := h.confirmDirectoryTrust(context.Background(), launcher, "t3", cwd, "", false, nil)
	if err == nil || !strings.Contains(err.Error(), "unrecognized dialog") {
		t.Fatalf("literal JSON screen trust decision confirmed=%v error=%v", confirmed, err)
	}
	if len(launcher.keys) != 0 {
		t.Fatalf("literal JSON screen injected trust keys: %v", launcher.keys)
	}
}
