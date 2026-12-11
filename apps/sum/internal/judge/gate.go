package judge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const ContractSchema = "sum-judge-contract-v1"

type Contract struct {
	Schema             string `json:"schema"`
	Package            string `json:"package"`
	CLIContractVersion int    `json:"cli_contract_version"`
	Uses               []Use  `json:"uses"`
}

type Use struct {
	UseID              string `json:"use_id"`
	RequiredCapability string `json:"required_capability,omitempty"`
}

// Gate decides whether a pinned helper may be started.
// An empty key, a disable flag, or a pin mismatch returns before any process.
// A judgment request is sent only after the contract and required hook match.
type Gate struct {
	Checkout      string
	Pin           string
	Endpoint      string
	Qualified     []string
	Answerers     []string
	FallbackOrder []string
	Account       *string
	Usage         *uint32
	Recheck       func() error
}

func Artifact(checkout string) string {
	return filepath.Join(checkout, "tools", "judge", "target", "release", "sum-judge")
}

func (g Gate) Admit(ctx context.Context, useID string, key string, disabled bool) error {
	if err := g.ready(key, disabled); err != nil {
		return err
	}
	contract, err := g.readContract(ctx)
	if err != nil {
		return err
	}
	return admitUse(contract, useID, g.Qualified, key, disabled)
}

func (g Gate) ready(key string, disabled bool) error {
	if disabled || strings.TrimSpace(key) == "" {
		return errors.New("jev is not opted in")
	}
	return g.pinnedArtifact()
}

func (g Gate) pinnedArtifact() error {
	_, cleanup, err := g.bindArtifact()
	if cleanup != nil {
		cleanup()
	}
	return err
}

func (g Gate) bindArtifact() (string, func(), error) {
	if strings.TrimSpace(g.Pin) == "" {
		return "", nil, errors.New("judge artifact is not pinned")
	}
	path := Artifact(g.Checkout)
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", nil, errors.New("judge artifact is not a regular pinned file")
	}
	if info.Size() > 64<<20 {
		return "", nil, errors.New("judge artifact exceeds the pin read bound")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, 64<<20+1))
	if err != nil {
		return "", nil, err
	}
	if len(body) > 64<<20 {
		return "", nil, errors.New("judge artifact exceeds the pin read bound")
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != strings.TrimSpace(g.Pin) {
		return "", nil, errors.New("judge pin does not match the artifact")
	}
	temp, err := os.CreateTemp("", "sum-judge-*")
	if err != nil {
		return "", nil, err
	}
	if _, err = temp.Write(body); err != nil {
		temp.Close()
		os.Remove(temp.Name())
		return "", nil, err
	}
	if err = temp.Close(); err != nil {
		os.Remove(temp.Name())
		return "", nil, err
	}
	if err = os.Chmod(temp.Name(), 0o700); err != nil {
		os.Remove(temp.Name())
		return "", nil, err
	}
	return temp.Name(), func() { os.Remove(temp.Name()) }, nil
}

func admitUse(contract Contract, useID string, qualified []string, key string, disabled bool) error {
	if disabled || strings.TrimSpace(key) == "" {
		return errors.New("jev is not opted in")
	}
	if contract.CLIContractVersion != 1 {
		return errors.New("judge contract version is not compatible")
	}
	var required string
	found := false
	for _, use := range contract.Uses {
		if use.UseID == useID {
			found = true
			required = use.RequiredCapability
		}
	}
	if !found {
		return errors.New("unknown judgment use")
	}
	if required != "" && !contains(qualified, required) {
		return errors.New("qualified hook is not present")
	}
	return nil
}

// Start runs the exact gate before the pinned helper sees the request.
// Approval is the caller's current task authority, never the presence of a key.
func (g Gate) Start(ctx context.Context, useID string, qualified []string, key string, disabled bool, taskRevision int64, policyRevision uint64, approved bool, categories []string, input json.RawMessage) (json.RawMessage, error) {
	if disabled || strings.TrimSpace(key) == "" {
		return nil, errors.New("jev is not opted in")
	}
	path, cleanup, err := g.bindArtifact()
	if err != nil {
		return nil, err
	}
	defer cleanup()
	contract, err := g.probeContract(ctx, path)
	if err != nil {
		return nil, err
	}
	if g.Recheck != nil {
		if err = g.Recheck(); err != nil {
			return nil, err
		}
	}
	hooks := append([]string(nil), qualified...)
	if hooks == nil {
		hooks = []string{}
	}
	if err = admitUse(contract, useID, hooks, key, disabled); err != nil {
		return nil, err
	}
	if useID == "" {
		return nil, errors.New("judgment use is required")
	}
	body, err := g.consumerInvocation(useID, hooks, taskRevision, policyRevision, approved, categories, input)
	if err != nil {
		return nil, err
	}
	expected, err := canonicalDigest(ctx, path, body)
	if err != nil {
		return nil, err
	}
	if g.Recheck != nil {
		if err = g.Recheck(); err != nil {
			return nil, err
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, path, "consumer")
	cmd.Stdin = bytes.NewReader(body)
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Env = []string{"PATH=" + pathOrDefault(), "TYPESAFE_API_KEY=" + key}
	if strings.TrimSpace(g.Endpoint) != "" {
		cmd.Env = append(cmd.Env, "SUM_JEV_ENDPOINT="+strings.TrimSpace(g.Endpoint))
	}
	stdout := &limitedBuffer{limit: 2 << 20}
	stderr := &limitedBuffer{limit: 2 << 20}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	runErr := cmd.Run()
	if strings.Contains(stdout.String(), key) || strings.Contains(stderr.String(), key) {
		return nil, errors.New("judge output included the key")
	}
	if runErr != nil {
		return nil, errors.New("judge request failed")
	}
	return bindReport(stdout.Bytes(), body, expected)
}

func canonicalDigest(ctx context.Context, path string, body []byte) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, path, "digest")
	cmd.Stdin = bytes.NewReader(body)
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Env = []string{"PATH=" + pathOrDefault()}
	stdout := &limitedBuffer{limit: 256}
	stderr := &limitedBuffer{limit: 2 << 20}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return "", errors.New("judge result is not usable")
	}
	digest := strings.TrimSpace(stdout.String())
	if !validDigest(digest) {
		return "", errors.New("judge result is not usable")
	}
	return digest, nil
}

func validDigest(digest string) bool {
	rest, ok := strings.CutPrefix(digest, "fnv1a64:")
	if !ok || len(rest) != 16 {
		return false
	}
	for _, item := range rest {
		if item < '0' || (item > '9' && item < 'a') || item > 'f' {
			return false
		}
	}
	return true
}

func consumerInvocation(useID string, qualified []string, taskRevision int64, policyRevision uint64, approved bool, categories []string, input json.RawMessage) ([]byte, error) {
	return Gate{}.consumerInvocation(useID, qualified, taskRevision, policyRevision, approved, categories, input)
}

func (g Gate) consumerInvocation(useID string, qualified []string, taskRevision int64, policyRevision uint64, approved bool, categories []string, input json.RawMessage) ([]byte, error) {
	if len(input) == 0 || !json.Valid(input) {
		return nil, errors.New("judge input is not JSON")
	}
	if taskRevision <= 0 || policyRevision == 0 || !approved {
		return nil, errors.New("judge needs current task approval")
	}
	if qualified == nil {
		qualified = []string{}
	}
	if categories == nil {
		categories = []string{}
	}
	categories = append([]string(nil), categories...)
	for i := 1; i < len(categories); i++ {
		for j := i; j > 0 && categories[j] < categories[j-1]; j-- {
			categories[j], categories[j-1] = categories[j-1], categories[j]
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(invocationDocument{
		UseID: useID, RequestID: "task-" + strconv.FormatInt(taskRevision, 10), Deadline: 5000,
		TaskRevision: uint64(taskRevision), PolicyRevision: policyRevision,
		Facts: map[string]struct{}{}, Input: input,
		Policy: policyDocument{
			Enabled: true, Approved: approved, Allowed: answerersOrNative(g.Answerers), Fallback: preserveOrder(g.FallbackOrder),
			Categories: categories, Account: g.Account, Usage: g.Usage, Qualified: sortedCopy(qualified),
		},
	}); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

type invocationDocument struct {
	UseID          string              `json:"use_id"`
	RequestID      string              `json:"request_id"`
	Policy         policyDocument      `json:"policy"`
	Deadline       uint64              `json:"deadline_ms"`
	TaskRevision   uint64              `json:"task_revision"`
	PolicyRevision uint64              `json:"policy_revision"`
	Revoked        bool                `json:"revoked"`
	Cancelled      bool                `json:"cancelled"`
	Facts          map[string]struct{} `json:"facts"`
	Input          json.RawMessage     `json:"input"`
}

type policyDocument struct {
	Enabled     bool     `json:"enabled"`
	Approved    bool     `json:"approved"`
	Allowed     []string `json:"allowed_answerers"`
	Fallback    []string `json:"fallback_order"`
	Categories  []string `json:"permitted_data_categories"`
	Account     *string  `json:"account_context"`
	Usage       *uint32  `json:"usage_cap"`
	JevDisabled bool     `json:"jev_disabled"`
	Qualified   []string `json:"qualified_capabilities"`
}

func invocationDigest(raw []byte) string {
	sum := fnv.New64a()
	_, _ = sum.Write(raw)
	return "fnv1a64:" + hex.EncodeToString(sum.Sum(nil))
}

func answerersOrNative(values []string) []string {
	return sortedCopy(values)
}

func preserveOrder(values []string) []string {
	if len(values) == 0 {
		return []string{"native"}
	}
	return append([]string(nil), values...)
}

func sortedCopy(values []string) []string {
	if len(values) == 0 {
		return []string{"native"}
	}
	copied := append([]string(nil), values...)
	for i := 1; i < len(copied); i++ {
		for j := i; j > 0 && copied[j] < copied[j-1]; j-- {
			copied[j], copied[j-1] = copied[j-1], copied[j]
		}
	}
	return copied
}

func continuationForUse(useID, action string) bool {
	switch useID {
	case "work_kind":
		return action == "ordinary_native" || action == "route_task"
	case "tags":
		return action == "apply_tag" || action == "no_positive_tag"
	case "correction_retention":
		return action == "instruction_proposal" || action == "persist_instruction" || action == "no_instruction_persistence"
	case "routine_event_relevance":
		return action == "pass_event" || action == "suppress_optional_event"
	case "output_readability":
		return action == "keep_draft" || action == "advise_revision"
	case "reviewer":
		return action == "ordinary_reviewer_selection" || action == "reviewer_preference"
	case "computer":
		return action == "ordinary_computer_placement" || action == "computer_preference"
	case "saved_reset":
		return action == "saved_reset_unavailable" || action == "saved_reset_wait" || action == "saved_reset_authorized_candidate"
	case "inside_approved_job":
		return action == "normal_permission_handling" || action == "inside_approved_single_request"
	default:
		return false
	}
}

func typedContinuation(useID, appliedAnswer, action string) bool {
	switch useID {
	case "work_kind":
		if appliedAnswer != "" {
			return action == "route_task"
		}
		return action == "ordinary_native"
	case "tags":
		if appliedAnswer != "" && appliedAnswer != "no_tag" {
			return action == "apply_tag"
		}
		return action == "no_positive_tag"
	case "correction_retention":
		if appliedAnswer == "retain" {
			return action == "persist_instruction" || action == "instruction_proposal"
		}
		if appliedAnswer == "propose" {
			return action == "instruction_proposal"
		}
		return action == "no_instruction_persistence"
	case "routine_event_relevance":
		if appliedAnswer == "unrelated" {
			return action == "suppress_optional_event"
		}
		return action == "pass_event"
	case "output_readability":
		if appliedAnswer != "" && appliedAnswer != "clear" {
			return action == "advise_revision"
		}
		return action == "keep_draft"
	case "reviewer":
		if appliedAnswer != "" {
			return action == "reviewer_preference"
		}
		return action == "ordinary_reviewer_selection"
	case "computer":
		if appliedAnswer != "" {
			return action == "computer_preference"
		}
		return action == "ordinary_computer_placement"
	case "saved_reset":
		if appliedAnswer == "use" {
			return action == "saved_reset_authorized_candidate"
		}
		if appliedAnswer == "" || appliedAnswer == "wait" {
			return action == "saved_reset_wait"
		}
		return action == "saved_reset_unavailable"
	case "inside_approved_job":
		if appliedAnswer == "inside" {
			return action == "inside_approved_single_request"
		}
		return action == "normal_permission_handling"
	default:
		return false
	}
}

func preflightContinuation(useID, action, reason string) bool {
	switch useID {
	case "saved_reset":
		return action == "saved_reset_unavailable"
	case "work_kind":
		return action == "ordinary_native"
	case "tags":
		return action == "no_positive_tag"
	case "output_readability":
		return action == "keep_draft"
	case "correction_retention":
		return action == "no_instruction_persistence"
	case "routine_event_relevance":
		return action == "pass_event"
	case "reviewer":
		return action == "ordinary_reviewer_selection"
	case "computer":
		return action == "ordinary_computer_placement"
	case "inside_approved_job":
		return action == "normal_permission_handling"
	default:
		return false
	}
}

func knownContinuation(action string) bool {
	switch action {
	case "ordinary_native", "route_task", "apply_tag", "no_positive_tag", "instruction_proposal", "persist_instruction", "no_instruction_persistence", "pass_event", "suppress_optional_event", "keep_draft", "advise_revision", "ordinary_reviewer_selection", "reviewer_preference", "ordinary_computer_placement", "computer_preference", "saved_reset_unavailable", "saved_reset_wait", "saved_reset_authorized_candidate", "normal_permission_handling", "inside_approved_single_request":
		return true
	default:
		return false
	}
}

func bindReport(raw, invocation []byte, expectedDigest string) (json.RawMessage, error) {
	var sent struct {
		UseID          string `json:"use_id"`
		RequestID      string `json:"request_id"`
		Deadline       uint64 `json:"deadline_ms"`
		Revision       uint64 `json:"task_revision"`
		PolicyRevision uint64 `json:"policy_revision"`
		Input          struct {
			ExplicitPersistence bool `json:"explicitly_authorized_persistence"`
		} `json:"input"`
	}
	if json.Unmarshal(invocation, &sent) != nil {
		return nil, errors.New("judge result is not usable")
	}
	var report struct {
		UseID      string `json:"use_id"`
		RequestID  string `json:"request_id"`
		Digest     string `json:"invocation_digest"`
		Deadline   uint64 `json:"deadline_ms"`
		Activation struct {
			State  string `json:"state"`
			Reason string `json:"reason"`
		} `json:"activation"`
		Judgment *struct {
			Outcome        string `json:"outcome"`
			Answer         string `json:"answer"`
			UseID          string `json:"use_id"`
			RequestID      string `json:"request_id"`
			TaskRevision   uint64 `json:"task_revision"`
			PolicyRevision uint64 `json:"policy_revision"`
			Deadline       uint64 `json:"deadline_ms"`
		} `json:"judgment"`
		Application *struct {
			Decision string `json:"decision"`
			Answer   string `json:"answer"`
		} `json:"application"`
		Continuation struct {
			Action  string                     `json:"action"`
			Reason  string                     `json:"reason"`
			Details map[string]json.RawMessage `json:"details"`
		} `json:"continuation"`
		Revisions map[string]uint64 `json:"revisions"`
	}
	if json.Unmarshal(raw, &report) != nil || report.UseID != sent.UseID || report.RequestID != sent.RequestID || report.Activation.State == "" || report.Continuation.Action == "" {
		return nil, errors.New("judge result is not usable")
	}
	if !validDigest(expectedDigest) || !validDigest(report.Digest) || report.Digest != expectedDigest || report.Deadline != sent.Deadline || report.Deadline > sent.Deadline {
		return nil, errors.New("judge result is not usable")
	}
	if report.Revisions["task"] != sent.Revision || report.Revisions["policy"] != sent.PolicyRevision {
		return nil, errors.New("judge result is not usable")
	}
	if !continuationForUse(sent.UseID, report.Continuation.Action) {
		return nil, errors.New("judge result is not usable")
	}
	if report.Activation.State != "judged" && report.Continuation.Action == "inside_approved_single_request" {
		if report.Activation.State != "not_applicable" || report.Continuation.Reason != "exact existing grant wins before judgment" || report.Judgment != nil || report.Application != nil {
			return nil, errors.New("judge result is not usable")
		}
		return nil, errors.New("exact grant does not authorize a new effect")
	}
	if report.Activation.State != "judged" && report.Activation.State != "unapproved" && report.Activation.State != "disabled" && report.Activation.State != "not_applicable" && report.Activation.State != "invalid_input" && report.Activation.State != "unqualified_capability" && report.Activation.State != "unauthorized_data" {
		return nil, errors.New("judge result is not usable")
	}
	if report.Activation.State != "judged" {
		if report.Judgment != nil || report.Application != nil || !preflightContinuation(sent.UseID, report.Continuation.Action, report.Continuation.Reason) {
			return nil, errors.New("judge result is not usable")
		}
		switch report.Activation.State {
		case "unapproved", "disabled", "not_applicable":
			return raw, errors.New("judge abstained")
		default:
			return raw, errors.New("judge request failed")
		}
	}
	if report.Judgment == nil {
		return nil, errors.New("judge result is not usable")
	}
	outcome := report.Judgment.Outcome
	answer := report.Judgment.Answer
	if report.Judgment.UseID != sent.UseID || report.Judgment.RequestID != sent.RequestID || report.Judgment.TaskRevision != sent.Revision || report.Judgment.PolicyRevision != sent.PolicyRevision || report.Judgment.Deadline != sent.Deadline {
		return nil, errors.New("judge result is not usable")
	}
	decision := ""
	if report.Application != nil {
		decision = report.Application.Decision
		if decision != "applied" && decision != "rejected" {
			return nil, errors.New("judge result is not usable")
		}
	}
	appliedAnswer := ""
	if decision == "applied" {
		appliedAnswer = report.Application.Answer
	}
	if !typedContinuation(sent.UseID, appliedAnswer, report.Continuation.Action) {
		return nil, errors.New("judge result is not usable")
	}
	if sent.UseID == "correction_retention" && (answer == "retain" || appliedAnswer == "retain") {
		if report.Continuation.Action == "persist_instruction" && !sent.Input.ExplicitPersistence {
			return nil, errors.New("judge result is not usable")
		}
		if report.Continuation.Action == "instruction_proposal" && sent.Input.ExplicitPersistence {
			return nil, errors.New("judge result is not usable")
		}
	}
	switch outcome {
	case "answered":
		if decision != "applied" || appliedAnswer != answer || answer == "" {
			return nil, errors.New("judge result is not usable")
		}
		return raw, nil
	case "abstained":
		if report.Application == nil || report.Application.Decision != "rejected" || answer != "" {
			return nil, errors.New("judge result is not usable")
		}
		return raw, errors.New("judge abstained")
	case "failed":
		if report.Application == nil || report.Application.Decision != "rejected" || answer != "" {
			return nil, errors.New("judge result is not usable")
		}
		return raw, errors.New("judge request failed")
	default:
		return nil, errors.New("judge result is not usable")
	}
}

func detailTrue(details map[string]json.RawMessage, key string) bool {
	raw, ok := details[key]
	if !ok {
		return false
	}
	var value bool
	return json.Unmarshal(raw, &value) == nil && value
}

func (g Gate) readContract(ctx context.Context) (Contract, error) {
	path, cleanup, err := g.bindArtifact()
	if err != nil {
		return Contract{}, err
	}
	defer cleanup()
	return g.probeContract(ctx, path)
}

func (g Gate) probeContract(ctx context.Context, path string) (Contract, error) {
	var contract Contract
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, path, "contract")
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Env = []string{"PATH=" + pathOrDefault()}
	stdout := &limitedBuffer{limit: 2 << 20}
	cmd.Stdout = stdout
	if err := cmd.Run(); err != nil {
		return contract, errors.New("judge contract probe failed")
	}
	if err := json.Unmarshal(stdout.Bytes(), &contract); err != nil || contract.Schema != ContractSchema || contract.Package != "sum-judge" || contract.CLIContractVersion != 1 {
		return contract, errors.New("judge contract is not usable")
	}
	return contract, nil
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		return 0, errors.New("output cap")
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) Bytes() []byte { return b.buf.Bytes() }

func (b *limitedBuffer) String() string { return b.buf.String() }

func pathOrDefault() string {
	if path := os.Getenv("PATH"); path != "" {
		return path
	}
	return "/usr/bin:/bin"
}

func withoutKey(env []string) []string {
	var out []string
	for _, item := range env {
		if strings.HasPrefix(item, "TYPESAFE_API_KEY=") {
			continue
		}
		out = append(out, item)
	}
	return out
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
