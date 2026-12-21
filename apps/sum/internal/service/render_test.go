package service

import (
	"encoding/xml"
	"reflect"
	"strings"
	"testing"
)

func TestApprovedPlatformNeutralSupervisorRendering(t *testing.T) {
	executable := "/Applications/Sum & Tools/sum"
	plist := darwinPlist("org.sum.render-test", executable, "/state/sum-config", "/helper checkout", "/opt/python 3.13/bin/python3.13", "sha256:test", "review,routine", "/grants/100%.json", "work-account", "/opt/remainder 100%/remainder")
	var parsed struct {
		Args []string `xml:"dict>array>string"`
	}
	if err := xml.Unmarshal([]byte(plist), &parsed); err != nil {
		t.Fatalf("rendered plist is not valid XML: %v\n%s", err, plist)
	}
	if !reflect.DeepEqual(parsed.Args, []string{executable, "host", "run"}) {
		t.Fatalf("rendered plist program arguments: %+v", parsed.Args)
	}
	for _, want := range []string{"<key>RunAtLoad</key><true/>", "<key>KeepAlive</key><true/>", "<key>ProcessType</key><string>Background</string>", "<key>StandardOutPath</key>", "<key>StandardErrorPath</key>", "SUM_HELPER_CHECKOUT", "<key>SUM_ROUTE_PYTHON</key><string>/opt/python 3.13/bin/python3.13</string>", "SUM_JUDGE_PIN", "SUM_JUDGE_HOOKS", "SUM_JUDGMENT_GRANTS", "SUM_ACCOUNT_EVIDENCE", "<key>SUM_REMAINDER_BIN</key><string>/opt/remainder 100%/remainder</string>", "host.out.log", "host.err.log"} {
		if !strings.Contains(plist, want) {
			t.Fatalf("rendered plist missing %q:\n%s", want, plist)
		}
	}

	unit := linuxUnit("/opt/sum 100%/$bin/sum", "/var/lib/sum-state", "/helper checkout", "/opt/python 3.13/bin/python3.13", "sha256:test", "review,routine", "/grants/100%.json", "work-account", "/opt/remainder 100%/remainder")
	for _, want := range []string{"Restart=on-failure", "RestartSec=2", "UMask=0077", "StandardOutput=journal", "StandardError=journal", "WantedBy=default.target", `Environment="SUM_STATE_DIR=/var/lib/sum-state"`, `Environment="SUM_ROUTE_PYTHON=/opt/python 3.13/bin/python3.13"`, `Environment="SUM_ACCOUNT_EVIDENCE=work-account"`, `Environment="SUM_JUDGMENT_GRANTS=/grants/100%%.json"`, `Environment="SUM_REMAINDER_BIN=/opt/remainder 100%%/remainder"`, `ExecStart="/opt/sum 100%%/$$bin/sum" host run`} {
		if !strings.Contains(unit, want) {
			t.Fatalf("rendered systemd unit missing %q:\n%s", want, unit)
		}
	}
}

func TestApprovedServiceEnvironmentRejectsLineBreakInjection(t *testing.T) {
	for _, value := range []string{"good", "", "100%/$HOME"} {
		if err := validateServiceEnvironment(value); err != nil {
			t.Fatalf("valid environment %q rejected: %v", value, err)
		}
	}
	for _, value := range []string{"bad\nExecStart=/bin/false", "bad\r\nEnvironment=X=1", "bad\x00"} {
		if err := validateServiceEnvironment(value); err == nil {
			t.Fatalf("line-break environment %q accepted", value)
		}
	}
}
