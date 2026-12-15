// Package protocol defines the local host's versioned request and response types.
package protocol

import (
	"encoding/json"
	"encoding/json/jsontext"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

const Version = 4

type Skill struct {
	Source  store.SkillSource `json:"source"`
	Content string            `json:"content"`
	Version string            `json:"version"`
}

type Request struct {
	Version             int      `json:"version"`
	Command             string   `json:"command"`
	Space               string   `json:"space,omitempty"`
	RequestID           string   `json:"request_id,omitempty"`
	Text                string   `json:"text,omitempty"`
	Name                string   `json:"name,omitempty"`
	DecisionID          int64    `json:"decision_id,omitempty"`
	AttemptID           int64    `json:"attempt_id,omitempty"`
	After               int64    `json:"after,omitempty"`
	DecisionRevision    int64    `json:"decision_revision,omitempty"`
	TargetRevision      int64    `json:"target_revision,omitempty"`
	Kind                string   `json:"kind,omitempty"`
	Origin              string   `json:"origin,omitempty"`
	ArtifactHost        string   `json:"artifact_host,omitempty"`
	ArtifactPath        string   `json:"artifact_path,omitempty"`
	Root                string   `json:"root,omitempty"`
	RelativePath        string   `json:"relative_path,omitempty"`
	TaskID              int64    `json:"task_id,omitempty"`
	Policy              string   `json:"policy,omitempty"`
	Profile             string   `json:"profile,omitempty"`
	Harness             string   `json:"harness,omitempty"`
	Parentage           string   `json:"parentage,omitempty"`
	ParentAddress       string   `json:"parent_address,omitempty"`
	Argv                []string `json:"argv,omitempty"`
	Cwd                 string   `json:"cwd,omitempty"`
	Authority           string   `json:"authority,omitempty"`
	Issue               int64    `json:"issue,omitempty"`
	Repo                string   `json:"repo,omitempty"`
	HoldID              int64    `json:"hold_id,omitempty"`
	WaitsOn             int64    `json:"waits_on,omitempty"`
	Role                string   `json:"role,omitempty"`
	Checkout            string   `json:"checkout,omitempty"`
	PolicyPath          string   `json:"policy_path,omitempty"`
	HelpersPath         string   `json:"helpers_path,omitempty"`
	Coordination        string   `json:"coordination,omitempty"`
	Pin                 string   `json:"pin,omitempty"`
	Remainder           []string `json:"remainder,omitempty"`
	Preference          string   `json:"preference,omitempty"`
	Admission           string   `json:"admission,omitempty"`
	Evidence            string   `json:"evidence,omitempty"`
	UseID               string   `json:"use_id,omitempty"`
	Qualified           []string `json:"qualified,omitempty"`
	Operation           string   `json:"operation,omitempty"`
	Require             []string `json:"require,omitempty"`
	AccountEvidence     []string `json:"account_evidence,omitempty"`
	TechnicalBoundary   string   `json:"technical_boundary,omitempty"`
	CurrentRevision     string   `json:"-"`
	InspectedArgv       []string `json:"-"`
	InspectedCommand    string   `json:"-"`
	InspectedHarness    string   `json:"-"`
	InspectedExecutable string   `json:"-"`
	InspectedNoDaemon   bool     `json:"-"`

	ConnectionSpec         *store.ConnectionSpec `json:"connection_spec,omitempty"`
	GrantSpec              *store.GrantSpec      `json:"grant_spec,omitempty"`
	ConnectionID           string                `json:"connection_id,omitempty"`
	AccountEpoch           string                `json:"account_epoch,omitempty"`
	GrantID                string                `json:"grant_id,omitempty"`
	ActionID               string                `json:"action_id,omitempty"`
	TargetScope            store.TargetScope     `json:"target_scope,omitempty"`
	Input                  jsontext.Value        `json:"input,omitempty"`
	IdempotencyKey         string                `json:"idempotency_key,omitempty"`
	RunID                  int64                 `json:"run_id,omitempty"`
	StepID                 int64                 `json:"step_id,omitempty"`
	CapabilityToken        string                `json:"capability_token,omitempty"`
	ActionCallID           string                `json:"action_call_id,omitempty"`
	QuestionID             string                `json:"question_id,omitempty"`
	ProviderRequestID      string                `json:"provider_request_id,omitempty"`
	ProviderRequestVersion int64                 `json:"provider_request_version,omitempty"`
	QuestionOperation      string                `json:"question_operation,omitempty"`
	Choice                 string                `json:"choice,omitempty"`
	SettledBy              string                `json:"settled_by,omitempty"`
	ExpiresAt              int64                 `json:"expires_at,omitempty"`
	OAuthConfig            *store.OAuthConfig    `json:"oauth_config,omitempty"`
	ClientSecret           string                `json:"client_secret,omitempty"`
	RelaySecret            string                `json:"relay_secret,omitempty"`
	OAuthAttemptID         string                `json:"oauth_attempt_id,omitempty"`
	OAuthState             string                `json:"oauth_state,omitempty"`
	OAuthCode              string                `json:"oauth_code,omitempty"`
	RelayTime              int64                 `json:"relay_time,omitempty"`
	RelaySignature         string                `json:"relay_signature,omitempty"`

	RoutineSpec    *store.RoutineSpec `json:"routine_spec,omitempty"`
	RoutineID      string             `json:"routine_id,omitempty"`
	Limit          int64              `json:"limit,omitempty"`
	IncludeDeleted bool               `json:"include_deleted,omitempty"`
}

type Response struct {
	Version          int                 `json:"version"`
	EngineConfigured bool                `json:"engine_configured,omitempty"`
	Error            string              `json:"error,omitempty"`
	Receipt          *store.Receipt      `json:"receipt,omitempty"`
	Snapshot         *store.Snapshot     `json:"snapshot,omitempty"`
	Decision         *store.Decision     `json:"decision,omitempty"`
	Result           *store.Result       `json:"result,omitempty"`
	View             *store.View         `json:"view,omitempty"`
	Results          []store.Result      `json:"results,omitempty"`
	Spaces           []string            `json:"spaces,omitempty"`
	AttemptID        int64               `json:"attempt_id,omitempty"`
	AttemptState     string              `json:"attempt_state,omitempty"`
	Updates          *store.Updates      `json:"updates,omitempty"`
	Skill            *Skill              `json:"skill,omitempty"`
	SkillSources     []store.SkillSource `json:"skill_sources,omitempty"`
	Projects         []store.Project     `json:"projects,omitempty"`
	Task             *store.WorkTask     `json:"task,omitempty"`
	Board            *store.Board        `json:"board,omitempty"`
	Screen           *string             `json:"screen,omitempty"`
	Attach           string              `json:"attach,omitempty"`
	AttachSocket     string              `json:"attach_socket,omitempty"`
	Advice           json.RawMessage     `json:"advice,omitempty"`

	Connections       []store.Connection       `json:"connections,omitempty"`
	Connection        *store.Connection        `json:"connection,omitempty"`
	ConnectionGrants  []store.ConnectionGrant  `json:"connection_grants,omitempty"`
	ConnectionGrant   *store.ConnectionGrant   `json:"connection_grant,omitempty"`
	ActionIntent      *store.ActionIntent      `json:"action_intent,omitempty"`
	ActionReceipt     jsontext.Value           `json:"action_receipt,omitempty"`
	ProviderQuestions []store.ProviderQuestion `json:"provider_questions,omitempty"`
	ProviderQuestion  *store.ProviderQuestion  `json:"provider_question,omitempty"`
	AuthAttemptID     string                   `json:"auth_attempt_id,omitempty"`
	AuthorizationURL  string                   `json:"authorization_url,omitempty"`
	AuthExpiresAt     int64                    `json:"auth_expires_at,omitempty"`
	CredentialState   string                   `json:"credential_state,omitempty"`
	CapabilityToken   string                   `json:"capability_token,omitempty"`

	Routine           *store.Routine             `json:"routine,omitempty"`
	RoutineRevision   *store.RoutineRevision     `json:"routine_revision,omitempty"`
	RoutinePreview    []store.RoutineFirePreview `json:"routine_preview"`
	RoutineView       *store.RoutineView         `json:"routine_view,omitempty"`
	RoutineViews      []store.RoutineView        `json:"routine_views"`
	RoutineOccurrence *store.RoutineOccurrence   `json:"routine_occurrence,omitempty"`
	RoutineRun        *store.RoutineRunDetail    `json:"routine_run,omitempty"`
	PausedRoutines    []store.Routine            `json:"paused_routines"`
}
