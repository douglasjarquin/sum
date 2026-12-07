package service

import (
	"encoding/xml"
	"reflect"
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
