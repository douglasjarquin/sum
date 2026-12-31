package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func copyFileForTest(t *testing.T, source, destination string) {
	t.Helper()
	info, err := os.Lstat(source)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("fixture source %s is not regular", source)
	}
	if err = os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	perm := os.FileMode(0644)
	if info.Mode().Perm()&0111 != 0 {
		perm = 0755
	}
	if err = os.WriteFile(destination, body, perm); err != nil {
		t.Fatal(err)
	}
}

func moduleFixture(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Clean(filepath.Join(wd, "..", ".."))
	target := filepath.Join(t.TempDir(), "sum-module")
	for _, name := range []string{"go.mod", "go.sum"} {
		copyFileForTest(t, filepath.Join(source, name), filepath.Join(target, name))
	}
	for _, dir := range []string{"cmd", "internal"} {
		err = filepath.WalkDir(filepath.Join(source, dir), func(path string, item fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(source, path)
			if err != nil {
				return err
			}
			if item.IsDir() {
				return os.MkdirAll(filepath.Join(target, rel), 0755)
			}
			// install.sh is embedded by internal/update, so the module does not build without it.
			if strings.HasSuffix(path, ".go") || rel == filepath.Join("internal", "update", "install.sh") {
				copyFileForTest(t, path, filepath.Join(target, rel))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range sidecarSources {
		copyFileForTest(t, filepath.Join(source, "sidecar", name), filepath.Join(target, "sidecar", name))
	}
	fixturePackage := `{"private":true,"type":"module","dependencies":{"fixture-runtime":"1.0.0"},"devDependencies":{"typescript":"5.9.3"}}`
	if err := os.WriteFile(filepath.Join(target, "sidecar", "package.json"), []byte(fixturePackage), 0644); err != nil {
		t.Fatal(err)
	}
	fixtureLock := `{"name":"fixture","lockfileVersion":3,"requires":true,"packages":{"":{"dependencies":{"fixture-runtime":"1.0.0"},"devDependencies":{"typescript":"5.9.3"}},"node_modules/fixture-runtime":{"version":"1.0.0"},"node_modules/@scope/fixture-scoped":{"version":"1.0.0"},"node_modules/typescript":{"version":"5.9.3","dev":true}}}`
	if err := os.WriteFile(filepath.Join(target, "sidecar", "package-lock.json"), []byte(fixtureLock), 0644); err != nil {
		t.Fatal(err)
	}
	modules := filepath.Join(target, "sidecar", "node_modules", "fixture-runtime")
	if err = os.MkdirAll(modules, 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(modules, "index.js"), []byte("export {};\n"), 0644); err != nil {
		t.Fatal(err)
	}
	scoped := filepath.Join(target, "sidecar", "node_modules", "@scope", "fixture-scoped")
	if err = os.MkdirAll(scoped, 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(scoped, "index.js"), []byte("export {};\n"), 0644); err != nil {
		t.Fatal(err)
	}
	devPackage := filepath.Join(target, "sidecar", "node_modules", "typescript")
	if err = os.MkdirAll(devPackage, 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(devPackage, "index.js"), []byte("dev-only\n"), 0644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(target, "sidecar", "node_modules", ".bin")
	if err = os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(bin, "tsc"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	extraneous := filepath.Join(target, "sidecar", "node_modules", "extraneous-unlocked")
	if err = os.MkdirAll(extraneous, 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(extraneous, "index.js"), []byte("extraneous\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return target
}

func extractTarGzForTest(t *testing.T, archive, destination string) {
	t.Helper()
	if err := os.MkdirAll(destination, 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("tar", "-xzf", archive, "-C", destination)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("extract %s: %v: %s", archive, err, out)
	}
}

func archiveNamesForTest(t *testing.T, archive string) map[string]bool {
	t.Helper()
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	reader := tar.NewReader(gz)
	names := map[string]bool{}
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names[strings.TrimSuffix(header.Name, "/")] = true
	}
	return names
}

func TestApprovedReleaseMatrixBuildsManifestsChecksumsAndInstallLayout(t *testing.T) {
	if testing.Short() {
		t.Skip("release matrix smoke is not a short test")
	}
	source := moduleFixture(t)
	out := filepath.Join(t.TempDir(), "release")
	nodeDir := t.TempDir()
	nodeBinary := filepath.Join(nodeDir, "node")
	if err := os.WriteFile(nodeBinary, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	result, err := Package(context.Background(), Options{SourceDir: source, OutputDir: out, Version: "0.0.0-test", Commit: "0123456789abcdef", NodeBinary: func(context.Context, Target) (string, error) { return nodeBinary, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Artifacts) != len(DefaultTargets) {
		t.Fatalf("artifact count: %+v", result.Artifacts)
	}
	checksums, err := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	seenTargets := map[string]bool{}
	for _, artifact := range result.Artifacts {
		seenTargets[artifact.Target] = true
		if !strings.Contains(string(checksums), artifact.SHA256+"  "+filepath.Base(artifact.Path)) {
			t.Fatalf("checksum manifest omits %s", artifact.Path)
		}
		sum, _, err := hashFile(artifact.Path)
		if err != nil || sum != artifact.SHA256 {
			t.Fatalf("artifact checksum %s got=%s err=%v", artifact.Path, sum, err)
		}
		rootName := "sum-0.0.0-test-" + strings.ReplaceAll(artifact.Target, "/", "-")
		names := archiveNamesForTest(t, artifact.Path)
		for _, want := range []string{rootName + "/bin/sum", rootName + "/bin/node", rootName + "/bin/sidecar/main.ts", rootName + "/bin/sidecar/node_modules/fixture-runtime/index.js", rootName + "/bin/sidecar/node_modules/@scope/fixture-scoped/index.js", rootName + "/install.sh", rootName + "/uninstall.sh", rootName + "/manifest.json", rootName + "/manifest.sha256"} {
			if !names[want] {
				t.Fatalf("%s missing archive entry %s", artifact.Path, want)
			}
		}
		for unwanted := range names {
			if strings.Contains(unwanted, "/node_modules/typescript") || strings.Contains(unwanted, "/node_modules/.bin") || strings.Contains(unwanted, "/node_modules/extraneous-unlocked") {
				t.Fatalf("development or shim dependency packaged: %s", unwanted)
			}
		}
	}
	for _, target := range DefaultTargets {
		if !seenTargets[target.String()] {
			t.Fatalf("target %s missing from %+v", target, result.Artifacts)
		}
	}

	secondOut := filepath.Join(t.TempDir(), "release")
	secondResult, err := Package(context.Background(), Options{SourceDir: source, OutputDir: secondOut, Version: "0.0.0-test", Commit: "0123456789abcdef", NodeBinary: func(context.Context, Target) (string, error) { return nodeBinary, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if len(secondResult.Artifacts) != len(result.Artifacts) {
		t.Fatalf("second packaging artifact count: %+v", secondResult.Artifacts)
	}
	for index, artifact := range result.Artifacts {
		second := secondResult.Artifacts[index]
		if artifact.Target != second.Target || artifact.SHA256 != second.SHA256 || artifact.Size != second.Size || filepath.Base(artifact.Path) != filepath.Base(second.Path) {
			t.Fatalf("release artifact bytes are not reproducible at %d: first=%+v second=%+v", index, artifact, second)
		}
	}

	var hostArtifact string
	hostTarget := runtime.GOOS + "/" + runtime.GOARCH
	for _, artifact := range result.Artifacts {
		if artifact.Target == hostTarget {
			hostArtifact = artifact.Path
		}
	}
	if hostArtifact == "" {
		t.Fatalf("host target %s missing", hostTarget)
	}
	extracted := filepath.Join(t.TempDir(), "extract")
	extractTarGzForTest(t, hostArtifact, extracted)
	rootName := "sum-0.0.0-test-" + strings.ReplaceAll(hostTarget, "/", "-")
	packageRoot := filepath.Join(extracted, rootName)
	manifestBody, err := os.ReadFile(filepath.Join(packageRoot, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest packageManifest
	if err = json.Unmarshal(manifestBody, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.SchemaVersion != 1 || manifest.Version != "0.0.0-test" || manifest.Commit != "0123456789abcdef" || manifest.CGOEnabled || manifest.Target.String() != hostTarget || len(manifest.Files) == 0 {
		t.Fatalf("manifest: %+v", manifest)
	}
	sum := sha256.Sum256(manifestBody)
	recorded, err := os.ReadFile(filepath.Join(packageRoot, "manifest.sha256"))
	if err != nil || !strings.HasPrefix(string(recorded), hex.EncodeToString(sum[:])+"  manifest.json") {
		t.Fatalf("manifest checksum: %q %v", recorded, err)
	}
	prefix := filepath.Join(t.TempDir(), "prefix")
	cmd := exec.Command("sh", filepath.Join(packageRoot, "install.sh"), prefix)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install layout: %v: %s", err, output)
	}
	for _, path := range []string{filepath.Join(prefix, "lib", "sum", "sum"), filepath.Join(prefix, "lib", "sum", "node"), filepath.Join(prefix, "lib", "sum", "sidecar", "main.ts"), filepath.Join(prefix, "lib", "sum", "manifest.json"), filepath.Join(prefix, "lib", "sum", "uninstall.sh")} {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("installed path %s: %v %v", path, info, err)
		}
	}
	link, err := os.Readlink(filepath.Join(prefix, "bin", "sum"))
	if err != nil || link != "../lib/sum/sum" {
		t.Fatalf("installed symlink %q: %v", link, err)
	}
	version, err := exec.Command(filepath.Join(prefix, "bin", "sum"), "version").CombinedOutput()
	if err != nil || !strings.Contains(string(version), "0.0.0-test") || !strings.Contains(string(version), "0123456789abcdef") {
		t.Fatalf("installed version: %q %v", version, err)
	}
	cmd = exec.Command("sh", filepath.Join(prefix, "lib", "sum", "uninstall.sh"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("uninstall layout: %v: %s", err, output)
	}
	if _, err = os.Lstat(filepath.Join(prefix, "lib", "sum")); !os.IsNotExist(err) {
		t.Fatalf("install directory remains: %v", err)
	}
	if _, err = os.Lstat(filepath.Join(prefix, "bin", "sum")); !os.IsNotExist(err) {
		t.Fatalf("installed symlink remains: %v", err)
	}

	occupied := filepath.Join(t.TempDir(), "occupied")
	if err = os.MkdirAll(filepath.Join(occupied, "lib", "sum"), 0755); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("sh", filepath.Join(packageRoot, "install.sh"), occupied).CombinedOutput(); err == nil || !strings.Contains(string(output), "already installed") {
		t.Fatalf("install over existing runtime: err=%v output=%q", err, output)
	}
	conflicting := filepath.Join(t.TempDir(), "conflicting")
	if err = os.MkdirAll(filepath.Join(conflicting, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink("/bin/false", filepath.Join(conflicting, "bin", "sum")); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("sh", filepath.Join(packageRoot, "install.sh"), conflicting).CombinedOutput(); err == nil || !strings.Contains(string(output), "refusing to replace it") {
		t.Fatalf("install over unrelated link: err=%v output=%q", err, output)
	}

	for _, artifact := range result.Artifacts {
		targetRootName := "sum-0.0.0-test-" + strings.ReplaceAll(artifact.Target, "/", "-")
		targetExtract := filepath.Join(t.TempDir(), "extract")
		extractTarGzForTest(t, artifact.Path, targetExtract)
		targetPackageRoot := filepath.Join(targetExtract, targetRootName)
		targetPrefix := filepath.Join(t.TempDir(), "prefix")
		if output, installErr := exec.Command("sh", filepath.Join(targetPackageRoot, "install.sh"), targetPrefix).CombinedOutput(); installErr != nil {
			t.Fatalf("install layout for %s: %v: %s", artifact.Target, installErr, output)
		}
		for _, path := range []string{filepath.Join(targetPrefix, "lib", "sum", "sum"), filepath.Join(targetPrefix, "lib", "sum", "node"), filepath.Join(targetPrefix, "lib", "sum", "sidecar", "main.ts"), filepath.Join(targetPrefix, "lib", "sum", "manifest.json"), filepath.Join(targetPrefix, "lib", "sum", "uninstall.sh")} {
			info, statErr := os.Lstat(path)
			if statErr != nil || !info.Mode().IsRegular() {
				t.Fatalf("installed %s path %s: %v %v", artifact.Target, path, info, statErr)
			}
		}
		link, linkErr := os.Readlink(filepath.Join(targetPrefix, "bin", "sum"))
		if linkErr != nil || link != "../lib/sum/sum" {
			t.Fatalf("installed %s symlink %q: %v", artifact.Target, link, linkErr)
		}
		manifestBody, readErr := os.ReadFile(filepath.Join(targetPrefix, "lib", "sum", "manifest.json"))
		if readErr != nil {
			t.Fatal(readErr)
		}
		var targetManifest packageManifest
		if err = json.Unmarshal(manifestBody, &targetManifest); err != nil {
			t.Fatal(err)
		}
		if targetManifest.Target.String() != artifact.Target || targetManifest.CGOEnabled {
			t.Fatalf("installed %s manifest: %+v", artifact.Target, targetManifest)
		}
		if output, uninstallErr := exec.Command("sh", filepath.Join(targetPrefix, "lib", "sum", "uninstall.sh")).CombinedOutput(); uninstallErr != nil {
			t.Fatalf("uninstall layout for %s: %v: %s", artifact.Target, uninstallErr, output)
		}
		if _, err = os.Lstat(filepath.Join(targetPrefix, "lib", "sum")); !os.IsNotExist(err) {
			t.Fatalf("%s install directory remains: %v", artifact.Target, err)
		}
		if _, err = os.Lstat(filepath.Join(targetPrefix, "bin", "sum")); !os.IsNotExist(err) {
			t.Fatalf("%s installed symlink remains: %v", artifact.Target, err)
		}
	}
}

func TestApprovedReleaseArchiveBytesAreDeterministic(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "pkg")
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "sum"), []byte("binary"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "manifest.json"), []byte("{}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(parent, "first.tar.gz")
	second := filepath.Join(parent, "second.tar.gz")
	if err := createTarGz(parent, "pkg", first); err != nil {
		t.Fatal(err)
	}
	if err := createTarGz(parent, "pkg", second); err != nil {
		t.Fatal(err)
	}
	firstSHA, _, err := hashFile(first)
	if err != nil {
		t.Fatal(err)
	}
	secondSHA, _, err := hashFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if firstSHA != secondSHA {
		t.Fatalf("archive hashes are not reproducible: %s != %s", firstSHA, secondSHA)
	}
	firstBytes, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	secondBytes, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstBytes, secondBytes) {
		t.Fatal("archive bytes are not reproducible")
	}
	if err = verifyTarGz(first, "pkg", root); err != nil {
		t.Fatal(err)
	}
}

func TestApprovedPinnedNodeChecksumMatrixIsComplete(t *testing.T) {
	if len(nodeArchiveSHA256) != len(DefaultTargets) {
		t.Fatalf("node checksum targets: %+v", nodeArchiveSHA256)
	}
	for _, target := range DefaultTargets {
		sum := nodeArchiveSHA256[target.String()]
		if len(sum) != 64 {
			t.Fatalf("target %s checksum %q", target, sum)
		}
		if _, err := hex.DecodeString(sum); err != nil {
			t.Fatalf("target %s checksum is not hex: %v", target, err)
		}
	}
}

func TestApprovedPinnedNodeDownloadRejectsMissingAndMismatchedChecksums(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write([]byte("not the pinned node archive"))
	}))
	defer server.Close()
	_, err := ensureNodeArchive(context.Background(), Options{NodeVersion: DefaultNodeVersion, NodeCacheDir: t.TempDir(), NodeBaseURL: server.URL}, Target{GOOS: "linux", GOARCH: "amd64"})
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("wrong pinned node checksum accepted: %v", err)
	}
	_, err = ensureNodeArchive(context.Background(), Options{NodeVersion: DefaultNodeVersion, NodeCacheDir: t.TempDir(), NodeBaseURL: server.URL}, Target{GOOS: "linux", GOARCH: "riscv64"})
	if err == nil || !strings.Contains(err.Error(), "no pinned node checksum") {
		t.Fatalf("unpinned node target accepted: %v", err)
	}
}

func TestApprovedReleaseRejectsNonSemanticVersionMetadata(t *testing.T) {
	for _, version := range []string{"foo", "1.2", "1.2.3 bad", "../1.2.3"} {
		if _, err := Package(context.Background(), Options{Version: version}); err == nil {
			t.Fatalf("invalid release version %q accepted", version)
		}
	}
	for _, version := range []string{"dev", "0.1.0", "v1.2.3-rc.1", "1.2.3+build.7"} {
		if !validVersion.MatchString(version) {
			t.Fatalf("valid release version %q rejected", version)
		}
	}
}
