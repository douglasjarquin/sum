package service

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestApprovedServiceDefinitionUsesForegroundHost(t *testing.T) {
	t.Setenv("SUM_HELPER_CHECKOUT", "")
	executable := "/Applications/Sum Tools/sum"
	data, err := definition(executable)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Args []string `xml:"dict>array>string"`
	}
	if err = xml.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parsed.Args, []string{executable, "host", "run"}) {
		t.Fatalf("service program arguments: %+v", parsed)
	}
	text := string(data)
	for _, want := range []string{"<key>Label</key><string>" + label + "</string>", "<key>RunAtLoad</key><true/>", "<key>KeepAlive</key><true/>", "<key>ProcessType</key><string>Background</string>", "<key>StandardOutPath</key>", "<key>StandardErrorPath</key>", "host.out.log", "host.err.log"} {
		if !strings.Contains(text, want) {
			t.Fatalf("service definition missing %s: %s", want, text)
		}
	}
	if _, err = definition("relative/sum"); err == nil {
		t.Fatal("relative service executable accepted")
	}
	if _, err = definition("/tmp/sum\nmalicious"); err == nil {
		t.Fatal("service executable with a line break accepted")
	}
}

func TestGrantFilenameIsNotRewritten(t *testing.T) {
	t.Setenv("SUM_HELPER_CHECKOUT", "")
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
	unit := linuxUnit("/usr/local/bin/sum", "/state", "", "", "", "", "/var/grants/%h/$HOME/judgment-grants.json", "work-account", "")
	if !strings.Contains(unit, `Environment="SUM_JUDGMENT_GRANTS=/var/grants/%%h/$HOME/judgment-grants.json"`) || strings.Contains(unit, `$$HOME`) {
		t.Fatalf("linux unit rewrote the grant filename: %s", unit)
	}
	if !strings.Contains(unit, `Environment="SUM_ACCOUNT_EVIDENCE=work-account"`) || strings.Contains(unit, "TYPESAFE_API_KEY") {
		t.Fatalf("linux unit did not keep the account name list: %s", unit)
	}
}

func TestApprovedDarwinSetupStartAndStatusUseOwnerOnlyLaunchAgent(t *testing.T) {
	t.Setenv("SUM_HELPER_CHECKOUT", "")
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "launchctl.log")
	marker := filepath.Join(root, "loaded")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + log + "'\nif [ \"$1\" = bootstrap ]; then touch '" + marker + "'; exit 0; fi\nif [ \"$1\" = print ]; then if [ -f '" + marker + "' ]; then printf 'org.sum.test-setup\\n\\tstate = running\\n\\tpid = 441\\n'; exit 0; fi; exit 1; fi\nif [ \"$1\" = bootout ]; then rm -f '" + marker + "'; exit 0; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("HOME", root)
	t.Setenv("SUM_STATE_DIR", filepath.Join(root, "state"))
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.test-setup")
	t.Setenv("SUM_ACCOUNT_EVIDENCE", "work-account")
	t.Setenv("SUM_REMAINDER_BIN", "/opt/remainder/bin/remainder")
	if err := Setup(); err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(root, "Library", "LaunchAgents", "org.sum.test-setup.plist")
	info, err := os.Lstat(plist)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatalf("plist mode=%o", info.Mode().Perm())
	}
	body, err := os.ReadFile(plist)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<key>RunAtLoad</key><true/>", "<key>KeepAlive</key><true/>", "<key>ProcessType</key><string>Background</string>", "SUM_ACCOUNT_EVIDENCE", "work-account", "<key>SUM_REMAINDER_BIN</key><string>/opt/remainder/bin/remainder</string>", "host.out.log", "host.err.log"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("plist missing %q:\n%s", want, body)
		}
	}
	logDir := filepath.Join(root, "state", "sum", "logs")
	logInfo, err := os.Lstat(logDir)
	if err != nil || !logInfo.IsDir() || logInfo.Mode().Perm() != 0700 {
		t.Fatalf("log directory mode: %+v %v", logInfo, err)
	}
	status, err := Status()
	if err != nil {
		t.Fatal(err)
	}
	if !status.Configured || !status.Loaded || !status.Running || status.Platform != "darwin" || status.State != "running" || status.Linger != "not_applicable" {
		t.Fatalf("darwin supervisor status: %+v", status)
	}
	if !strings.Contains(status.SessionRequirement, "Aqua") || len(status.Prerequisites) == 0 {
		t.Fatalf("darwin prerequisites missing: %+v", status)
	}
	calls, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(calls), "bootstrap gui/") {
		t.Fatalf("launchctl calls: %q %v", calls, err)
	}
}

// Setup qualifies the route interpreter before it writes or loads anything, so an unreadable version leaves no LaunchAgent behind.
func TestDarwinSetupWritesNothingForAMalformedInterpreterVersion(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "launchctl.log")
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+log+"'\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	python := filepath.Join(root, "python3")
	if err := os.WriteFile(python, []byte("#!/bin/sh\necho /opt/python/bin/python3\necho 3.11.garbage\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("HOME", root)
	t.Setenv("SUM_STATE_DIR", filepath.Join(root, "state"))
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.test-malformed-python")
	t.Setenv("SUM_HELPER_CHECKOUT", filepath.Join(root, "helper"))
	t.Setenv("SUM_ROUTE_PYTHON", python)
	if err := Setup(); err == nil || !strings.Contains(err.Error(), "unreadable version") {
		t.Fatalf("setup accepted a malformed interpreter version: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "Library", "LaunchAgents")); !os.IsNotExist(err) {
		t.Fatalf("setup created the LaunchAgents directory: %v", err)
	}
	if _, err := os.Lstat(log); !os.IsNotExist(err) {
		t.Fatalf("setup called launchctl: %v", err)
	}
}

func TestApprovedDarwinUninstallBootsOutAndRemovesOwnerOnlyDefinition(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.test-uninstall")
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "launchctl.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + log + "'\nif [ \"$1\" = bootout ]; then echo 'No such process' >&2; exit 3; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	agents := filepath.Join(root, "Library", "LaunchAgents")
	if err := os.MkdirAll(agents, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(agents, "org.sum.test-uninstall.plist")
	if err := os.WriteFile(path, []byte("<plist/>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Uninstall(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("definition remains: %v", err)
	}
	calls, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(calls), "bootout gui/") {
		t.Fatalf("launchctl calls: %q %v", calls, err)
	}
	if err := Uninstall(); err != nil {
		t.Fatalf("uninstall is not idempotent: %v", err)
	}
}

func TestApprovedDarwinStatusReportsOrphanedRunningJobWithoutMisleadingEnablement(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.test-orphan")
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$1" = print ]; then
	printf 'state = running\n\tpid = 441\n'
	exit 0
fi
exit 1
`
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	status, err := Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.Configured || !status.Loaded || !status.Running || status.State != "orphaned_running" {
		t.Fatalf("orphaned launchd job status: %+v", status)
	}
	if status.Enabled != EnabledStateNotApplicable || status.Enabled == "false" {
		t.Fatalf("darwin enablement is misleading: %+v", status)
	}
}

func TestDarwinSetupLeavesNoDefinitionWhenTheServiceCannotStart(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte("#!/bin/sh\necho 'Bootstrap failed: 125: Domain does not support specified action' >&2\nexit 125\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("HOME", root)
	t.Setenv("SUM_STATE_DIR", filepath.Join(root, "state"))
	t.Setenv("SUM_SERVICE_LABEL", "org.sum.test-cannot-start")
	t.Setenv("SUM_HELPER_CHECKOUT", "")
	if err := Setup(); err == nil || !strings.Contains(err.Error(), "launchctl bootstrap") {
		t.Fatalf("setup without a launchd domain: %v", err)
	}
	if configured, err := Configured(); err != nil || configured {
		t.Fatalf("a definition that cannot start was kept: %t, %v", configured, err)
	}
}
