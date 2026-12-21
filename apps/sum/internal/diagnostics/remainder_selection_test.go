package diagnostics

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRemainderSelectionRowReportsHostUsageEvidenceConfiguration(t *testing.T) {
	root := shortTemp(t)
	executable := filepath.Join(root, "bin", "remainder")
	writeExecutable(t, executable, "#!/bin/sh\nexit 0\n")
	notExecutable := filepath.Join(root, "bin", "remainder-plain")
	if err := os.WriteFile(notExecutable, []byte("plain"), 0o600); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(root, "bin", "remainder-link")
	if err := os.Symlink(executable, linked); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		bin  string
		want Status
	}{
		{name: "unset", bin: "", want: StatusUnknown},
		{name: "relative", bin: "remainder", want: StatusIncompatible},
		{name: "missing", bin: filepath.Join(root, "absent"), want: StatusUnavailable},
		{name: "not-executable", bin: notExecutable, want: StatusUnavailable},
		{name: "directory", bin: filepath.Join(root, "bin"), want: StatusUnavailable},
		{name: "executable", bin: executable, want: StatusOK},
		{name: "symlinked-executable", bin: linked, want: StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := checkRemainderSelection(Options{RemainderBin: tc.bin})
			if check.Name != "remainder_selection" || check.Status != tc.want {
				t.Fatalf("status=%s want %s: %+v", check.Status, tc.want, check)
			}
			if check.Status != StatusOK && check.Action == "" {
				t.Fatalf("non-ok row has no operator action: %+v", check)
			}
			if check.Details["credential_contents_read"] != false {
				t.Fatalf("row does not state that credentials were not read: %+v", check.Details)
			}
		})
	}
}

func TestDoctorProbesTheConfiguredRemainderAndReportsSelectionRow(t *testing.T) {
	options, _, _, _, _ := prepareFixture(t)
	configured := filepath.Join(shortTemp(t), "remainder")
	writeExecutable(t, configured, "#!/bin/sh\nexit 0\n")
	t.Setenv("SUM_REMAINDER_BIN", configured)
	probed := ""
	options.RunCommand = func(_ context.Context, name string, _ ...string) CommandResult {
		if filepath.Base(name) == "remainder" {
			probed = name
			return CommandResult{Stdout: `{"schema_version":"v2","outcome":"complete","observations":[]}`}
		}
		return CommandResult{Stdout: "hc-test 1.0\n"}
	}
	report, err := Run(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if got := checkByName(report, "remainder_selection"); got.Status != StatusOK || got.Details["executable"] != configured {
		t.Fatalf("selection row: %+v", got)
	}
	if got := checkByName(report, "remainder"); got.Status != StatusOK || got.Details["source"] != "SUM_REMAINDER_BIN" || probed != configured {
		t.Fatalf("contract probe did not use the configured executable %q (probed %q): %+v", configured, probed, got)
	}
}
