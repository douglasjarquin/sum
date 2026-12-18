package main

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
)

const defaultModel = "gpt-6.1-terra"

func runtimeFiles() (node, sidecar string, err error) {
	executable, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return "", "", err
	}
	root := filepath.Dir(executable)
	return filepath.Join(root, "node"), filepath.Join(root, "sidecar"), nil
}
func privateDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0700 || stat.Uid != uint32(os.Getuid()) {
		return errors.New("engine profile must be owned by the current user and private")
	}
	return nil
}
func privateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Getuid()) {
		return errors.New("engine file must be owned by the current user and private")
	}
	return nil
}

type engineExecutionConfig struct {
	Provider         string `json:"provider"`
	Account          string `json:"account"`
	Model            string `json:"model"`
	Route            string `json:"route"`
	Template         string `json:"template"`
	CredentialSHA256 string `json:"credential_sha256"`
}

func validExecutionToken(value string, max int) bool {
	if len(value) == 0 || len(value) > max {
		return false
	}
	for _, r := range value {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// validExecutionAccount enforces the non-secret account evidence format. The
// account is a stable routing-authority claim, never credential material, so
// secret-shaped values — API key prefixes, bearer tokens, and JWT-shaped
// three-segment values — are rejected alongside whitespace and controls.
func validExecutionAccount(account string) bool {
	if !validExecutionToken(account, 256) {
		return false
	}
	if strings.HasPrefix(account, "sk-") || strings.HasPrefix(account, "ghp_") {
		return false
	}
	if strings.Count(account, ".") == 2 {
		return false
	}
	return true
}

func validExecutionCredentialSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func engineExecutionIdentity(profile string) (engineExecutionConfig, error) {
	identity := engineExecutionConfig{}
	path := filepath.Join(profile, "execution.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return identity, nil
	}
	if err := privateFile(path); err != nil {
		return identity, err
	}
	file, err := os.Open(path)
	if err != nil {
		return identity, err
	}
	defer file.Close()
	// Verify the open descriptor itself so a swapped entry cannot substitute a
	// different file between the link check and the bounded read.
	info, err := file.Stat()
	if err != nil {
		return identity, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Getuid()) {
		return identity, errors.New("engine execution identity must be a regular file owned by the current user and private")
	}
	body, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil {
		return identity, err
	}
	if len(body) > 4096 {
		return identity, errors.New("engine execution identity is too large")
	}
	if err = json.Unmarshal(body, &identity, json.RejectUnknownMembers(true)); err != nil {
		return identity, errors.New("engine execution identity is not valid JSON")
	}
	if identity.Provider != "openai-codex" || !validExecutionAccount(identity.Account) || !validModel(identity.Model) || !validExecutionToken(identity.Route, 128) || !validExecutionToken(identity.Template, 256) || !validExecutionCredentialSHA256(identity.CredentialSHA256) {
		return identity, errors.New("engine execution identity is incomplete or invalid")
	}
	return identity, nil
}

func configureEngine(h *host.Host, base string) error {
	profile := filepath.Join(base, "sum", "engine")
	auth := filepath.Join(profile, "auth.json")
	if _, err := os.Lstat(auth); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := privateDirectory(profile); err != nil {
		return err
	}
	if err := privateFile(auth); err != nil {
		return err
	}
	modelPath := filepath.Join(profile, "model")
	if err := privateFile(modelPath); err != nil {
		return errors.New("engine model is not configured as a private regular file")
	}
	modelBytes, err := os.ReadFile(modelPath)
	if err != nil {
		return errors.New("engine model is not configured")
	}
	model := strings.TrimSpace(string(modelBytes))
	if !validModel(model) {
		return errors.New("engine model is invalid")
	}
	node, sidecar, err := runtimeFiles()
	if err != nil {
		return err
	}
	script := filepath.Join(sidecar, "main.ts")
	if _, err = os.Stat(node); err != nil {
		return errors.New("optional engine runtime is missing; rebuild the app")
	}
	if _, err = os.Stat(script); err != nil {
		return errors.New("optional engine sidecar is missing; rebuild the app")
	}
	identity, err := engineExecutionIdentity(profile)
	if err != nil {
		return err
	}
	if identity.Provider != "" && identity.Model != model {
		return errors.New("engine execution identity model does not match the configured model")
	}
	return h.ConfigureBackend(&engine.Pi{Node: node, Script: script, Profile: profile, Model: model, Provider: identity.Provider, Account: identity.Account, Route: identity.Route, Template: identity.Template, CredentialSHA256: identity.CredentialSHA256})
}
func validModel(model string) bool {
	if len(model) == 0 || len(model) > 128 {
		return false
	}
	for _, r := range model {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.' || r == '_') {
			return false
		}
	}
	return true
}
func loginEngine(base, model string) error {
	if !validModel(model) {
		return errors.New("invalid model name")
	}
	profile := filepath.Join(base, "sum", "engine")
	if err := os.MkdirAll(profile, 0700); err != nil {
		return err
	}
	if err := privateDirectory(profile); err != nil {
		return err
	}
	auth := filepath.Join(profile, "auth.json")
	if err := privateFile(auth); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	node, sidecar, err := runtimeFiles()
	if err != nil {
		return err
	}
	cmd := exec.Command(node, filepath.Join(sidecar, "login.ts"))
	cmd.Dir = profile
	cmd.Env = []string{"HOME=" + profile, "PATH=/usr/bin:/bin", "SUM_PI_PROFILE=" + profile}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err = cmd.Run(); err != nil {
		return fmt.Errorf("engine sign-in did not complete: %w", err)
	}
	if err = privateFile(filepath.Join(profile, "auth.json")); err != nil {
		return err
	}
	return writeModel(profile, model)
}
func writeModel(profile, model string) error {
	file, err := os.CreateTemp(profile, ".model-")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if _, err = file.WriteString(model + "\n"); err != nil {
		file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(profile, "model"))
}
