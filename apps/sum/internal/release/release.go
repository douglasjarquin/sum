// Package release builds reproducible optional-app release archives.
package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

type Target struct {
	GOOS   string `json:"goos"`
	GOARCH string `json:"goarch"`
}

func (t Target) String() string { return t.GOOS + "/" + t.GOARCH }
func (t Target) artifactGOARCH() string {
	if t.GOARCH == "amd64" {
		return "x64"
	}
	return t.GOARCH
}

var DefaultTargets = []Target{
	{GOOS: "darwin", GOARCH: "arm64"},
	{GOOS: "darwin", GOARCH: "amd64"},
	{GOOS: "linux", GOARCH: "amd64"},
	{GOOS: "linux", GOARCH: "arm64"},
}

const DefaultNodeVersion = "22.23.4"

type Options struct {
	SourceDir    string
	OutputDir    string
	Version      string
	Commit       string
	Targets      []Target
	GoTool       string
	NodeVersion  string
	NodeBaseURL  string
	NodeCacheDir string
	// NodeBinary is an optional test hook naming a local replacement binary.
	// Production packaging downloads the pinned, checksummed upstream archive for each target.
	NodeBinary func(context.Context, Target) (string, error)
}

type Artifact struct {
	Target string `json:"target"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type Result struct {
	Version       string     `json:"version"`
	Commit        string     `json:"commit"`
	GoVersion     string     `json:"go_version"`
	NodeVersion   string     `json:"node_version"`
	Artifacts     []Artifact `json:"artifacts"`
	ChecksumsPath string     `json:"checksums_path"`
}

type fileEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   uint32 `json:"mode"`
}

type packageManifest struct {
	SchemaVersion int         `json:"schema_version"`
	Version       string      `json:"version"`
	Commit        string      `json:"commit"`
	Target        Target      `json:"target"`
	GoVersion     string      `json:"go_version"`
	NodeVersion   string      `json:"node_version"`
	CGOEnabled    bool        `json:"cgo_enabled"`
	Files         []fileEntry `json:"files"`
}

var validVersion = regexp.MustCompile(`^(?:dev|v?[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)$`)

func Package(ctx context.Context, options Options) (Result, error) {
	var result Result
	if options.Version == "" {
		options.Version = "dev"
	}
	if !validVersion.MatchString(options.Version) || len(options.Version) > 128 {
		return result, errors.New("release version must be dev or a bounded semantic version")
	}
	if len(options.Commit) > 128 || strings.ContainsAny(options.Commit, "\x00\r\n\t ") {
		return result, errors.New("release commit must be bounded metadata without whitespace")
	}
	if options.Commit == "" {
		options.Commit = "unknown"
	}
	if len(options.Targets) == 0 {
		options.Targets = append([]Target{}, DefaultTargets...)
	}
	if options.GoTool == "" {
		options.GoTool = "go"
	}
	if options.NodeVersion == "" {
		options.NodeVersion = DefaultNodeVersion
	}
	if options.NodeBaseURL == "" {
		options.NodeBaseURL = "https://nodejs.org/dist"
	}
	source, err := filepath.Abs(options.SourceDir)
	if err != nil {
		return result, err
	}
	options.SourceDir = source
	if options.OutputDir == "" {
		return result, errors.New("release output directory is required")
	}
	output, err := filepath.Abs(options.OutputDir)
	if err != nil {
		return result, err
	}
	if err = validateSource(source); err != nil {
		return result, err
	}
	goVersion, err := validateGoTool(ctx, options.GoTool, source)
	if err != nil {
		return result, err
	}
	if err = os.MkdirAll(output, 0755); err != nil {
		return result, err
	}
	work, err := os.MkdirTemp("", "sum-release-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(work)
	result = Result{Version: options.Version, Commit: options.Commit, GoVersion: goVersion, NodeVersion: options.NodeVersion, Artifacts: []Artifact{}}
	lines := make([]string, 0, len(options.Targets))
	for _, target := range options.Targets {
		if err = validateTarget(target); err != nil {
			return result, err
		}
		artifact, line, err := packageTarget(ctx, options, target, goVersion, work)
		if err != nil {
			return result, fmt.Errorf("package %s: %w", target, err)
		}
		result.Artifacts = append(result.Artifacts, artifact)
		lines = append(lines, line)
	}
	sort.Strings(lines)
	checksumText := strings.Join(lines, "\n") + "\n"
	checksumsPath := filepath.Join(output, "SHA256SUMS")
	if err = writeFileAtomic(checksumsPath, []byte(checksumText), 0644); err != nil {
		return result, err
	}
	result.ChecksumsPath = checksumsPath
	return result, nil
}

func validateTarget(target Target) error {
	for _, supported := range DefaultTargets {
		if target == supported {
			return nil
		}
	}
	return fmt.Errorf("unsupported release target %s", target)
}

func validateSource(source string) error {
	for _, required := range []string{"go.mod", filepath.Join("cmd", "sum"), filepath.Join("sidecar", "main.ts"), filepath.Join("sidecar", "package-lock.json"), filepath.Join("sidecar", "node_modules")} {
		if _, err := os.Lstat(filepath.Join(source, required)); err != nil {
			return fmt.Errorf("release source missing %s: %w", required, err)
		}
	}
	return nil
}

func validateGoTool(ctx context.Context, goTool, source string) (string, error) {
	cmd := exec.CommandContext(ctx, goTool, "version")
	cmd.Env = cleanGoEnv(os.Environ(), nil)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go toolchain probe: %w", err)
	}
	fields := strings.Fields(string(out))
	if len(fields) < 3 || fields[0] != "go" || fields[1] != "version" {
		return "", fmt.Errorf("unexpected go version output %q", strings.TrimSpace(string(out)))
	}
	toolVersion := strings.TrimPrefix(fields[2], "go")
	mod, err := os.ReadFile(filepath.Join(source, "go.mod"))
	if err != nil {
		return "", err
	}
	moduleVersion := ""
	for _, line := range strings.Split(string(mod), "\n") {
		if strings.HasPrefix(line, "go ") {
			moduleVersion = strings.TrimSpace(strings.TrimPrefix(line, "go "))
			break
		}
	}
	if moduleVersion == "" {
		return "", errors.New("go.mod does not pin a Go version")
	}
	if toolVersion != moduleVersion {
		return "", fmt.Errorf("go toolchain %s does not match pinned go.mod version %s", toolVersion, moduleVersion)
	}
	return fields[2], nil
}

func cleanGoEnv(environ []string, overrides map[string]string) []string {
	result := make([]string, 0, len(environ)+8)
	for _, entry := range environ {
		if strings.HasPrefix(entry, "GOROOT=") || strings.HasPrefix(entry, "GOOS=") || strings.HasPrefix(entry, "GOARCH=") || strings.HasPrefix(entry, "CGO_ENABLED=") {
			continue
		}
		result = append(result, entry)
	}
	for key, value := range overrides {
		result = append(result, key+"="+value)
	}
	return result
}

func packageTarget(ctx context.Context, options Options, target Target, goVersion, work string) (Artifact, string, error) {
	var artifact Artifact
	name := "sum-" + options.Version + "-" + target.GOOS + "-" + target.GOARCH
	payloadParent := filepath.Join(work, "payload-"+target.GOOS+"-"+target.GOARCH)
	payload := filepath.Join(payloadParent, name)
	if err := os.MkdirAll(filepath.Join(payload, "bin"), 0755); err != nil {
		return artifact, "", err
	}
	binary, err := buildSum(ctx, options, target, work)
	if err != nil {
		return artifact, "", err
	}
	if err = copyRegularFile(binary, filepath.Join(payload, "bin", "sum"), 0755); err != nil {
		return artifact, "", err
	}
	node, err := releaseNode(ctx, options, target, work)
	if err != nil {
		return artifact, "", err
	}
	if err = copyRegularFile(node, filepath.Join(payload, "bin", "node"), 0755); err != nil {
		return artifact, "", err
	}
	if err = copySidecar(options.SourceDir, filepath.Join(payload, "bin", "sidecar")); err != nil {
		return artifact, "", err
	}
	if err = os.WriteFile(filepath.Join(payload, "install.sh"), []byte(installScript), 0755); err != nil {
		return artifact, "", err
	}
	if err = os.WriteFile(filepath.Join(payload, "uninstall.sh"), []byte(uninstallScript), 0755); err != nil {
		return artifact, "", err
	}
	entries, err := hashPayloadFiles(payload)
	if err != nil {
		return artifact, "", err
	}
	manifest := packageManifest{SchemaVersion: 1, Version: options.Version, Commit: options.Commit, Target: target, GoVersion: goVersion, NodeVersion: options.NodeVersion, CGOEnabled: false, Files: entries}
	manifestBody, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return artifact, "", err
	}
	manifestBody = append(manifestBody, '\n')
	if err = os.WriteFile(filepath.Join(payload, "manifest.json"), manifestBody, 0644); err != nil {
		return artifact, "", err
	}
	manifestSum := sha256.Sum256(manifestBody)
	if err = os.WriteFile(filepath.Join(payload, "manifest.sha256"), []byte(hex.EncodeToString(manifestSum[:])+"  manifest.json\n"), 0644); err != nil {
		return artifact, "", err
	}
	if target.GOOS == runtime.GOOS && target.GOARCH == runtime.GOARCH {
		cmd := exec.CommandContext(ctx, filepath.Join(payload, "bin", "sum"), "version")
		out, runErr := cmd.CombinedOutput()
		if runErr != nil || !strings.Contains(string(out), options.Version) || !strings.Contains(string(out), options.Commit) {
			return artifact, "", fmt.Errorf("host binary smoke failed: %v: %s", runErr, strings.TrimSpace(string(out)))
		}
	}
	archivePath := filepath.Join(options.OutputDir, name+".tar.gz")
	if err = createTarGz(payloadParent, name, archivePath); err != nil {
		return artifact, "", err
	}
	if err = verifyTarGz(archivePath, name, payload); err != nil {
		return artifact, "", err
	}
	sum, size, err := hashFile(archivePath)
	if err != nil {
		return artifact, "", err
	}
	base := filepath.Base(archivePath)
	artifact = Artifact{Target: target.String(), Path: archivePath, SHA256: sum, Size: size}
	return artifact, sum + "  " + base, nil
}

func buildSum(ctx context.Context, options Options, target Target, work string) (string, error) {
	output := filepath.Join(work, "sum-"+target.GOOS+"-"+target.GOARCH)
	ldflags := "-s -w -X github.com/douglasjarquin/sum/apps/sum/internal/buildinfo.Version=" + options.Version + " -X github.com/douglasjarquin/sum/apps/sum/internal/buildinfo.Commit=" + options.Commit
	cmd := exec.CommandContext(ctx, options.GoTool, "build", "-trimpath", "-buildvcs=false", "-ldflags", ldflags, "-o", output, "./cmd/sum")
	cmd.Dir = options.SourceDir
	cmd.Env = cleanGoEnv(os.Environ(), map[string]string{"GOOS": target.GOOS, "GOARCH": target.GOARCH, "CGO_ENABLED": "0", "GOFLAGS": "-mod=readonly"})
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build %s: %w: %s", target, err, strings.TrimSpace(string(out)))
	}
	if err := smokeBinary(output, target); err != nil {
		return "", err
	}
	return output, nil
}

func smokeBinary(path string, target Target) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	head := make([]byte, 4)
	if _, err = io.ReadFull(file, head); err != nil {
		return fmt.Errorf("binary smoke read: %w", err)
	}
	switch target.GOOS {
	case "linux":
		if head[0] != 0x7f || head[1] != 'E' || head[2] != 'L' || head[3] != 'F' {
			return errors.New("linux artifact is not an ELF binary")
		}
	case "darwin":
		if !(head[0] == 0xcf && head[1] == 0xfa && head[2] == 0xed && head[3] == 0xfe) && !(head[0] == 0xca && head[1] == 0xfe && head[2] == 0xba && head[3] == 0xbe) {
			return errors.New("darwin artifact is not a Mach-O binary")
		}
	}
	return nil
}

func hashFile(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

func hashPayloadFiles(root string) ([]fileEntry, error) {
	entries := []fileEntry{}
	err := filepath.WalkDir(root, func(path string, item fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if item.IsDir() {
			return nil
		}
		info, err := item.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("payload entry %s is not a regular file", path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		sum, size, err := hashFile(path)
		if err != nil {
			return err
		}
		entries = append(entries, fileEntry{Path: filepath.ToSlash(rel), SHA256: sum, Size: size, Mode: uint32(info.Mode().Perm())})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

func writeFileAtomic(path string, body []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".release-")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if _, err = temp.Write(body); err != nil {
		temp.Close()
		return err
	}
	if err = temp.Close(); err != nil {
		return err
	}
	if err = os.Chmod(tempName, perm); err != nil {
		return err
	}
	return os.Rename(tempName, path)
}
