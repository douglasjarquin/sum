package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var nodeArchiveSHA256 = map[string]string{
	"darwin/arm64": "037650d0839f457747396f052073fb48333d31bf5abd3c98b74da20d89ebb1ad",
	"darwin/amd64": "f42abca7aaac61efc57d49fb42ea84fc53bbeba9a749cb03a291ce6e4e7a69c1",
	"linux/amd64":  "1805bcd35e6815559bd2eb97db438d3fdb0eb3a5e6a977b7c1badca76337e9ce",
	"linux/arm64":  "6287aa46b6c375d816e63ae66d024fbbfd70404825aabdfdf898a970871d2f4b",
}

func releaseNode(ctx context.Context, options Options, target Target, work string) (string, error) {
	if options.NodeBinary != nil {
		path, err := options.NodeBinary(ctx, target)
		if err != nil {
			return "", err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return "", errors.New("test node binary is missing or empty")
		}
		return path, nil
	}
	archive, err := ensureNodeArchive(ctx, options, target)
	if err != nil {
		return "", err
	}
	directory := filepath.Join(work, "node-"+target.GOOS+"-"+target.GOARCH)
	if err = os.MkdirAll(directory, 0755); err != nil {
		return "", err
	}
	member := "node-v" + options.NodeVersion + "-" + target.GOOS + "-" + target.artifactGOARCH() + "/bin/node"
	cmd := exec.CommandContext(ctx, "tar", "-xJf", archive, "-C", directory, member)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("extract pinned node runtime: %w: %s", err, strings.TrimSpace(string(out)))
	}
	path := filepath.Join(directory, member)
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", errors.New("pinned node runtime is missing or empty")
	}
	return path, nil
}

func ensureNodeArchive(ctx context.Context, options Options, target Target) (string, error) {
	want, ok := nodeArchiveSHA256[target.String()]
	if !ok {
		return "", fmt.Errorf("no pinned node checksum for %s", target)
	}
	if options.NodeVersion != DefaultNodeVersion {
		return "", fmt.Errorf("node version %s does not match pinned release version %s", options.NodeVersion, DefaultNodeVersion)
	}
	cache := options.NodeCacheDir
	if cache == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		cache = filepath.Join(base, "sum-release", "node")
	}
	filename := "node-v" + options.NodeVersion + "-" + target.GOOS + "-" + target.artifactGOARCH() + ".tar.xz"
	path := filepath.Join(cache, filename)
	if sum, _, err := hashFile(path); err == nil && sum == want {
		return path, nil
	}
	if err := os.MkdirAll(cache, 0755); err != nil {
		return "", err
	}
	url := strings.TrimRight(options.NodeBaseURL, "/") + "/v" + options.NodeVersion + "/" + filename
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("node runtime download %s: %s", url, response.Status)
	}
	temp, err := os.CreateTemp(cache, ".node-")
	if err != nil {
		return "", err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	hash := sha256.New()
	if _, err = io.Copy(io.MultiWriter(temp, hash), response.Body); err != nil {
		temp.Close()
		return "", err
	}
	if err = temp.Close(); err != nil {
		return "", err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != want {
		return "", fmt.Errorf("node runtime checksum mismatch for %s: got %s, want pinned %s", filename, got, want)
	}
	if err = os.Chmod(tempName, 0644); err != nil {
		return "", err
	}
	if err = os.Rename(tempName, path); err != nil {
		return "", err
	}
	return path, nil
}
