package release

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var sidecarSources = []string{"main.ts", "policy.ts", "history.ts", "outcome.ts", "events.ts", "login.ts", "login-io.ts", "package.json", "package-lock.json"}

func copyRegularFile(source, destination string, perm os.FileMode) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", source)
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	if err = os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
		return err
	}
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

type packageLock struct {
	Packages map[string]struct {
		Dev bool `json:"dev"`
	} `json:"packages"`
}

func lockNodeModulePackages(lockPath string) (production map[string]bool, locked []string, err error) {
	body, err := os.ReadFile(lockPath)
	if err != nil {
		return nil, nil, err
	}
	var lock packageLock
	if err = json.Unmarshal(body, &lock); err != nil {
		return nil, nil, err
	}
	production = map[string]bool{}
	for name, entry := range lock.Packages {
		if name == "" {
			continue
		}
		if !strings.HasPrefix(name, "node_modules/") {
			return nil, nil, fmt.Errorf("package-lock contains non-node_modules package path %q", name)
		}
		locked = append(locked, name)
		if !entry.Dev {
			production[name] = true
		}
	}
	if len(production) == 0 {
		return nil, nil, fmt.Errorf("package-lock contains no production node_modules closure")
	}
	return production, locked, nil
}

func owningLockPackage(path string, locked []string) string {
	owner := ""
	for _, candidate := range locked {
		if path == candidate || strings.HasPrefix(path, candidate+"/") {
			if len(candidate) > len(owner) {
				owner = candidate
			}
		}
	}
	return owner
}

func entersUnlockedNestedModule(owner, path string) bool {
	if owner == "" || path == owner {
		return false
	}
	remainder := strings.TrimPrefix(path, owner+"/")
	return remainder == "node_modules" || strings.HasPrefix(remainder, "node_modules/") || strings.Contains(remainder, "/node_modules/") || strings.HasSuffix(remainder, "/node_modules")
}

func copySidecar(source, destination string) error {
	sidecar := filepath.Join(source, "sidecar")
	for _, name := range sidecarSources {
		if err := copyRegularFile(filepath.Join(sidecar, name), filepath.Join(destination, name), 0644); err != nil {
			return err
		}
	}
	production, locked, err := lockNodeModulePackages(filepath.Join(sidecar, "package-lock.json"))
	if err != nil {
		return err
	}
	modules := filepath.Join(sidecar, "node_modules")
	return filepath.WalkDir(modules, func(path string, item fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(modules, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == ".bin" || strings.HasPrefix(relSlash, ".bin/") {
			if item.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		lockPath := "node_modules/" + relSlash
		owner := owningLockPackage(lockPath, locked)
		omit := owner == "" || !production[owner] || entersUnlockedNestedModule(owner, lockPath)
		if omit {
			if item.IsDir() && owner != "" {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(destination, "node_modules", rel)
		if item.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		info, err := item.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("sidecar dependency %s is not a regular file", rel)
		}
		perm := os.FileMode(0644)
		if info.Mode().Perm()&0111 != 0 {
			perm = 0755
		}
		return copyRegularFile(path, target, perm)
	})
}

const installScript = `#!/bin/sh
set -eu
prefix=${1:-${SUM_INSTALL_PREFIX:-$HOME/.local}}
src=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
install_dir="$prefix/lib/sum"
link="$prefix/bin/sum"
if [ -e "$install_dir" ] || [ -L "$install_dir" ]; then
  echo "sum is already installed at $install_dir; uninstall it first" >&2
  exit 1
fi
if [ -e "$link" ] || [ -L "$link" ]; then
  echo "$link already exists; refusing to replace it" >&2
  exit 1
fi
mkdir -p "$prefix/lib" "$prefix/bin"
mkdir "$install_dir"
chmod 700 "$install_dir"
cp -R "$src/bin/." "$install_dir/"
cp "$src/manifest.json" "$src/manifest.sha256" "$src/uninstall.sh" "$install_dir/"
ln -s "../lib/sum/sum" "$link"
printf 'sum installed; run %s host run or %s host setup\n' "$link" "$link"
`

const uninstallScript = `#!/bin/sh
set -eu
install_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
case "$install_dir" in
  */lib/sum) prefix=${install_dir%/lib/sum} ;;
  *) echo "refusing to uninstall unexpected layout $install_dir" >&2; exit 1 ;;
esac
link="$prefix/bin/sum"
if [ -L "$link" ]; then
  target=$(readlink "$link")
  if [ "$target" != "../lib/sum/sum" ]; then
    echo "refusing to remove unrelated $link" >&2
    exit 1
  fi
  rm "$link"
elif [ -e "$link" ]; then
  echo "refusing to remove non-symlink $link" >&2
  exit 1
fi
cd "$prefix"
rm -rf "$install_dir"
printf 'sum installation removed; service definitions and application state were retained\n'
`
