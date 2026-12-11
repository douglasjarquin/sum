package service

import (
	"encoding/xml"
	"reflect"
	"strings"
	"testing"
)

func TestApprovedServiceDefinitionUsesForegroundHost(t *testing.T) {
	executable := "/Applications/Sum Tools/sum"
	data, err := definition(executable)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Label string   `xml:"dict>string"`
		Args  []string `xml:"dict>array>string"`
	}
	if err = xml.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Label != label || !reflect.DeepEqual(parsed.Args, []string{executable, "host", "run"}) {
		t.Fatalf("service definition: %+v", parsed)
	}
	if _, err = definition("relative/sum"); err == nil {
		t.Fatal("relative service executable accepted")
	}
}

func TestGrantFilenameIsNotRewritten(t *testing.T) {
	path := "/var/grants/$HOME/judgment-grants.json"
	t.Setenv("SUM_JUDGMENT_GRANTS", path)
	t.Setenv("SUM_ACCOUNT_EVIDENCE", "work-account")
	data, err := definition("/usr/local/bin/sum")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), path) || strings.Contains(string(data), "$$HOME") || !strings.Contains(string(data), "SUM_ACCOUNT_EVIDENCE") || !strings.Contains(string(data), "work-account") || strings.Contains(string(data), "TYPESAFE_API_KEY") {
		t.Fatalf("grant filename was rewritten: %s", data)
	}
	line := systemdEnvironment("SUM_JUDGMENT_GRANTS", path)
	if line != "Environment=\"SUM_JUDGMENT_GRANTS="+path+"\"" {
		t.Fatalf("linux grant filename was rewritten: %s", line)
	}
	unit := linuxUnit("/usr/local/bin/sum", "/state", "", "", "", "/var/grants/%h/$HOME/judgment-grants.json", "work-account")
	if !strings.Contains(unit, `Environment="SUM_JUDGMENT_GRANTS=/var/grants/%%h/$HOME/judgment-grants.json"`) || strings.Contains(unit, `$$HOME`) {
		t.Fatalf("linux unit rewrote the grant filename: %s", unit)
	}
	if !strings.Contains(unit, `Environment="SUM_ACCOUNT_EVIDENCE=work-account"`) || strings.Contains(unit, "TYPESAFE_API_KEY") {
		t.Fatalf("linux unit did not keep the account name list: %s", unit)
	}
}
