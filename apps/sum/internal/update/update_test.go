package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// releaseArchive builds a release archive whose sum prints marker and records its arguments.
func releaseArchive(t *testing.T, name, marker string) []byte {
	t.Helper()
	var body bytes.Buffer
	gz := gzip.NewWriter(&body)
	tw := tar.NewWriter(gz)
	files := []struct {
		path, content string
		mode          int64
	}{
		{"bin/sum", "#!/bin/sh\necho \"$*\" >> \"$(dirname \"$0\")/../calls\"\necho " + marker + "\n", 0755},
		{"bin/node", "node", 0755},
		{"bin/sidecar/main.ts", "sidecar", 0644},
		{"manifest.json", "{}", 0644},
		{"manifest.sha256", "sum", 0644},
		{"uninstall.sh", "#!/bin/sh\n", 0755},
	}
	for _, file := range files {
		header := &tar.Header{Name: name + "/" + file.path, Mode: file.mode, Size: int64(len(file.content)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(file.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

type releases struct {
	server   *httptest.Server
	versions []string
	archives map[string][]byte
	checksum func(version string, archive []byte) string
}

// serveReleases lists versions newest first beside an unrelated tool release and a prerelease.
func serveReleases(t *testing.T, versions ...string) *releases {
	t.Helper()
	r := &releases{versions: versions, archives: map[string][]byte{}}
	r.checksum = func(_ string, archive []byte) string {
		sum := sha256.Sum256(archive)
		return hex.EncodeToString(sum[:])
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	for _, version := range versions {
		r.archives[version] = releaseArchive(t, "sum-"+version+"-"+platform, "sum "+version)
	}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		base := "http://" + req.Host + "/download"
		if req.URL.Path == "/releases" {
			var b strings.Builder
			b.WriteString("[\n")
			asset := func(tag, file string) {
				fmt.Fprintf(&b, "  {\n    \"tag_name\": \"%s\",\n    \"assets\": [\n      {\n        \"browser_download_url\": \"%s/%s/%s\"\n      }\n    ]\n  },\n", tag, base, tag, file)
			}
			asset("sum-verify-v9.9.9", "sum-verify-9.9.9-"+platform+".tar.gz")
			asset("sum-v9.0.0-rc.1", "sum-9.0.0-rc.1-"+platform+".tar.gz")
			for _, version := range r.versions {
				asset("sum-v"+version, "sum-"+version+"-other-arch.tar.gz")
				asset("sum-v"+version, "sum-"+version+"-"+platform+".tar.gz")
			}
			b.WriteString("  {}\n]\n")
			_, _ = w.Write([]byte(b.String()))
			return
		}
		for version, archive := range r.archives {
			file := "sum-" + version + "-" + platform + ".tar.gz"
			switch req.URL.Path {
			case "/download/sum-v" + version + "/" + file:
				_, _ = w.Write(archive)
				return
			case "/download/sum-v" + version + "/SHA256SUMS":
				fmt.Fprintf(w, "%s  %s\n", r.checksum(version, archive), file)
				return
			}
		}
		http.NotFound(w, req)
	}))
	t.Cleanup(r.server.Close)
	t.Setenv("SUM_RELEASES_URL", r.server.URL+"/releases")
	return r
}

func runInstalled(t *testing.T, prefix string) string {
	t.Helper()
	out, err := os.ReadFile(filepath.Join(prefix, "lib", "sum", "sum"))
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestLatestIsTheNewestAppReleaseForThisPlatform(t *testing.T) {
	serveReleases(t, "1.3.0", "1.2.0")
	latest, err := Latest(testContext(t), t.TempDir())
	if err != nil || latest != "1.3.0" {
		t.Fatalf("latest = %q, %v", latest, err)
	}
}

func TestLatestFailsWhenNoAppReleaseIsPublished(t *testing.T) {
	serveReleases(t)
	if _, err := Latest(testContext(t), t.TempDir()); err == nil || !strings.Contains(err.Error(), "no Sum release is published") {
		t.Fatalf("latest without a release: %v", err)
	}
}

func TestInstallCreatesTheReleaseLayoutThenReplacesItAfterStoppingTheHost(t *testing.T) {
	r := serveReleases(t, "1.2.0")
	prefix := t.TempDir()
	if err := Install(testContext(t), prefix); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(prefix, "bin", "sum")
	if target, err := os.Readlink(link); err != nil || target != "../lib/sum/sum" {
		t.Fatalf("link = %q, %v", target, err)
	}
	for _, file := range []string{"node", "sidecar/main.ts", "manifest.json", "manifest.sha256", "uninstall.sh"} {
		if _, err := os.Stat(filepath.Join(prefix, "lib", "sum", file)); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Stat(filepath.Join(prefix, "lib", "sum")); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("installation directory mode: %v, %v", info, err)
	}
	if !strings.Contains(runInstalled(t, prefix), "sum 1.2.0") {
		t.Fatal("first install is not 1.2.0")
	}
	if _, err := os.Stat(filepath.Join(prefix, "calls")); err == nil {
		t.Fatal("a first install ran the installed command")
	}

	platform := runtime.GOOS + "-" + runtime.GOARCH
	r.versions = []string{"1.3.0", "1.2.0"}
	r.archives["1.3.0"] = releaseArchive(t, "sum-1.3.0-"+platform, "sum 1.3.0")
	if err := Install(testContext(t), prefix); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(runInstalled(t, prefix), "sum 1.3.0") {
		t.Fatal("update did not replace the installation")
	}
	calls, err := os.ReadFile(filepath.Join(prefix, "calls"))
	if err != nil || string(calls) != "host stop\n" {
		t.Fatalf("the update did not stop the host exactly once: %q, %v", calls, err)
	}
	leftovers, err := filepath.Glob(filepath.Join(prefix, "lib", ".sum-install.*"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("staging directories left behind: %v, %v", leftovers, err)
	}
}

func TestInstallKeepsTheInstallationWhenTheChecksumDiffers(t *testing.T) {
	r := serveReleases(t, "1.2.0")
	prefix := t.TempDir()
	if err := Install(testContext(t), prefix); err != nil {
		t.Fatal(err)
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	r.versions = []string{"1.3.0"}
	r.archives["1.3.0"] = releaseArchive(t, "sum-1.3.0-"+platform, "sum 1.3.0")
	r.checksum = func(string, []byte) string { return strings.Repeat("0", 64) }
	if err := Install(testContext(t), prefix); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("install with a wrong checksum: %v", err)
	}
	if !strings.Contains(runInstalled(t, prefix), "sum 1.2.0") {
		t.Fatal("a refused update changed the installation")
	}
	if _, err := os.Stat(filepath.Join(prefix, "calls")); err == nil {
		t.Fatal("a refused update stopped the host")
	}
}

func TestInstallRefusesToReplaceAnUnrelatedCommand(t *testing.T) {
	serveReleases(t, "1.2.0")
	prefix := t.TempDir()
	if err := os.Mkdir(filepath.Join(prefix, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(prefix, "bin", "sum")
	if err := os.WriteFile(other, []byte("other"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := Install(testContext(t), prefix); err == nil || !strings.Contains(err.Error(), "refusing to replace it") {
		t.Fatalf("install over an unrelated command: %v", err)
	}
	if body, err := os.ReadFile(other); err != nil || string(body) != "other" {
		t.Fatalf("unrelated command changed: %q, %v", body, err)
	}
	if _, err := os.Stat(filepath.Join(prefix, "lib", "sum")); err == nil {
		t.Fatal("a refused install left an installation")
	}
}

func TestPrefixOfRecognizesOnlyTheReleaseLayout(t *testing.T) {
	for executable, want := range map[string]string{
		"/home/me/.local/lib/sum/sum":    "/home/me/.local",
		"/opt/lib/sum/sum":               "/opt",
		"/repo/.artifacts/sum/sum":       "",
		"/home/me/.local/lib/sum/node":   "",
		"/home/me/.local/notlib/sum/sum": "",
		"/lib/sum/sum":                   "",
	} {
		got, ok := prefixOf(executable)
		if got != want || ok != (want != "") {
			t.Errorf("prefixOf(%q) = %q, %t; want %q", executable, got, ok, want)
		}
	}
}

func TestDueAllowsOneCheckPerInterval(t *testing.T) {
	stamp := filepath.Join(t.TempDir(), "sum", "update-check")
	now := time.Now()
	if !Due(stamp, now) {
		t.Fatal("first check is not due")
	}
	if Due(stamp, now.Add(checkInterval-time.Minute)) {
		t.Fatal("a second check inside the interval is due")
	}
	if !Due(stamp, now.Add(checkInterval+time.Minute)) {
		t.Fatal("a check after the interval is not due")
	}
	if !Due(stamp, now.Add(-time.Hour)) {
		t.Fatal("a stamp from the future suppresses the check")
	}
}

func TestLatestIsTheHighestVersionWhateverTheListingOrder(t *testing.T) {
	serveReleases(t, "1.9.1", "1.10.0", "1.2.0")
	latest, err := Latest(testContext(t), t.TempDir())
	if err != nil || latest != "1.10.0" {
		t.Fatalf("latest = %q, %v", latest, err)
	}
}

func TestADeadlineEndsACheckAgainstAServerThatNeverAnswers(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	t.Setenv("SUM_RELEASES_URL", server.URL+"/releases")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := Latest(ctx, t.TempDir()); err == nil {
		t.Fatal("a check against a silent server succeeded")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the check outlived its deadline by %s", elapsed)
	}
}

func TestInstallRefusesToReplaceAnUnrelatedDirectory(t *testing.T) {
	serveReleases(t, "1.2.0")
	prefix := t.TempDir()
	other := filepath.Join(prefix, "lib", "sum", "data")
	if err := os.MkdirAll(filepath.Dir(other), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Install(testContext(t), prefix); err == nil || !strings.Contains(err.Error(), "refusing to replace it") {
		t.Fatalf("install over an unrelated directory: %v", err)
	}
	if body, err := os.ReadFile(other); err != nil || string(body) != "other" {
		t.Fatalf("unrelated directory changed: %q, %v", body, err)
	}
}

func TestFirstInstallPutsTheCommandOnPathOnceAndLeavesNoStaging(t *testing.T) {
	serveReleases(t, "1.2.0")
	home := t.TempDir()
	prefix := filepath.Join(home, ".local")
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", "")
	t.Setenv("SHELL", "/bin/zsh")
	line := "export PATH=\"" + prefix + "/bin:$PATH\"\n"
	for attempt, want := range []string{"Added " + prefix + "/bin to PATH", "Open a new terminal"} {
		out, err := run(testContext(t), prefix, "open")
		if err != nil {
			t.Fatal(err)
		}
		// Without a terminal the installer names the command instead of opening it.
		if !strings.Contains(out, want) || !strings.Contains(out, "Run "+prefix+"/bin/sum to open Sum.") {
			t.Fatalf("attempt %d output:\n%s", attempt, out)
		}
		rc, err := os.ReadFile(filepath.Join(home, ".zshrc"))
		if err != nil || strings.Count(string(rc), line) != 1 {
			t.Fatalf("attempt %d rc file: %q, %v", attempt, rc, err)
		}
	}
	leftovers, err := filepath.Glob(filepath.Join(prefix, "lib", ".sum-install.*"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("staging directories left behind: %v, %v", leftovers, err)
	}
}

func TestFirstInstallUnderAnotherShellPrintsThePathLine(t *testing.T) {
	serveReleases(t, "1.2.0")
	home := t.TempDir()
	prefix := filepath.Join(home, ".local")
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/usr/bin/fish")
	out, err := run(testContext(t), prefix, "open")
	if err != nil || !strings.Contains(out, "Put "+prefix+"/bin first on PATH") {
		t.Fatalf("output: %q, %v", out, err)
	}
}

func TestFirstInstallUnderBashKeepsAnExistingLoginFile(t *testing.T) {
	serveReleases(t, "1.2.0")
	home := t.TempDir()
	prefix := filepath.Join(home, ".local")
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/bash")
	want := ".bashrc"
	if runtime.GOOS == "darwin" {
		// bash reads only the first login file that exists, so the line joins it.
		want = ".profile"
		if err := os.WriteFile(filepath.Join(home, want), []byte("existing\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := run(testContext(t), prefix, "open"); err != nil {
		t.Fatal(err)
	}
	rc, err := os.ReadFile(filepath.Join(home, want))
	if err != nil || !strings.Contains(string(rc), prefix+"/bin:$PATH") {
		t.Fatalf("%s: %q, %v", want, rc, err)
	}
	if _, err = os.Stat(filepath.Join(home, ".bash_profile")); err == nil {
		t.Fatal("a .bash_profile was created beside an existing login file")
	}
}
