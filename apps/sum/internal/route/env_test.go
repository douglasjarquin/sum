package route

import (
	"strings"
	"testing"
)

func TestHelperEnvForwardsOnlyHomeContextForLiveRemainder(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", "/home/operator")
	t.Setenv("XDG_DATA_HOME", "/home/operator/.local/share")
	t.Setenv("CODEX_HOME", "/home/operator/.codex-other")
	t.Setenv("GROK_AUTH", "inline-credential")
	t.Setenv("TYPESAFE_API_KEY", "key")
	if got := strings.Join(helperEnv([]string{"select", "--role", "build"}), " "); got != "PATH=/usr/bin:/bin" {
		t.Fatalf("file-only selection environment widened: %s", got)
	}
	got := strings.Join(helperEnv([]string{"select", "--remainder-live", "codex", "--remainder-bin", "/opt/remainder"}), " ")
	if got != "PATH=/usr/bin:/bin HOME=/home/operator XDG_DATA_HOME=/home/operator/.local/share" {
		t.Fatalf("live selection environment: %s", got)
	}
	t.Setenv("XDG_DATA_HOME", "")
	if got = strings.Join(helperEnv([]string{"select", "--remainder-live", "grok"}), " "); got != "PATH=/usr/bin:/bin HOME=/home/operator" {
		t.Fatalf("empty XDG_DATA_HOME was forwarded: %s", got)
	}
}
