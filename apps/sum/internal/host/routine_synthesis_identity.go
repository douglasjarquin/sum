package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

const (
	executionProviderKey = "execution_provider"
	executionAccountKey  = "execution_account"
	executionModelKey    = "execution_model"
	executionRouteKey    = "execution_route"
	executionTemplateKey = "execution_template"
)

func executionIdentityKeys() []string {
	return []string{executionProviderKey, executionAccountKey, executionModelKey, executionRouteKey, executionTemplateKey}
}

func synthesisModelFromArgv(argv []string) (string, error) {
	model := ""
	for index, arg := range argv {
		value := ""
		if arg == "--model" && index+1 < len(argv) {
			value = argv[index+1]
		} else if strings.HasPrefix(arg, "--model=") {
			value = strings.TrimPrefix(arg, "--model=")
		}
		if value == "" {
			continue
		}
		if len(value) > 128 || strings.ContainsAny(value, "\x00\r\n\t ") {
			return "", errors.New("admitted synthesis model is invalid")
		}
		if model != "" && model != value {
			return "", errors.New("admitted synthesis launch has conflicting models")
		}
		model = value
	}
	if model == "" {
		return "", errors.New("admitted synthesis launch does not prove its model")
	}
	return model, nil
}

func synthesisDecisionEvidenceFields(raw json.RawMessage, template string) map[string]string {
	fields := map[string]string{}
	if len(raw) == 0 || template == "" {
		return fields
	}
	var decision struct {
		Template   *string `json:"template"`
		Candidates []struct {
			Template string `json:"template"`
			Spend    *struct {
				Route string `json:"route"`
			} `json:"spend"`
			Allowance *struct {
				Provider        string `json:"provider"`
				AccountBinding  string `json:"account_binding"`
				AccountIdentity string `json:"account_identity"`
			} `json:"allowance"`
		} `json:"candidates"`
	}
	if json.Unmarshal(raw, &decision) != nil || decision.Template == nil || *decision.Template != template {
		return fields
	}
	matched := 0
	provider, account, spendRoute := "", "", ""
	for _, candidate := range decision.Candidates {
		if candidate.Template != template {
			continue
		}
		matched++
		if candidate.Spend != nil {
			spendRoute = candidate.Spend.Route
		}
		if candidate.Allowance != nil {
			provider = candidate.Allowance.Provider
			account = candidate.Allowance.AccountIdentity
			if candidate.Allowance.AccountBinding != "verified" {
				account = ""
			}
		}
	}
	if matched != 1 || provider == "" || account == "" || spendRoute == "" {
		return fields
	}
	fields[executionProviderKey] = provider
	fields[executionAccountKey] = account
	fields[executionRouteKey] = spendRoute
	return fields
}

func synthesisCommandArgv(ctx context.Context, host *Host, req protocol.Request, selection *store.Selection) ([]string, error) {
	var legacy struct {
		Command []string `json:"command_argv"`
	}
	if json.Unmarshal(selection.Launch, &legacy) == nil && len(legacy.Command) != 0 {
		return append([]string(nil), legacy.Command...), nil
	}
	probe := protocol.Request{Cwd: req.Cwd}
	if savedAccount := attemptField(selection.AdmissionAttempt, "account"); savedAccount != "" {
		probe.AccountEvidence = strings.Split(savedAccount, ",")
	}
	if err := host.bindPrivateCommand(ctx, &probe, selection); err != nil {
		return nil, fmt.Errorf("admitted synthesis launch inspection failed: %w", err)
	}
	if len(probe.InspectedArgv) == 0 {
		return nil, errors.New("admitted synthesis launch inspection did not prove its command")
	}
	return append([]string(nil), probe.InspectedArgv...), nil
}

func synthesisExecutionEvidence(ctx context.Context, host *Host, req protocol.Request, selection *store.Selection, scope map[string]string) (engine.ExecutionIdentity, error) {
	var identity engine.ExecutionIdentity
	if selection == nil || selection.Template == "" {
		return identity, errors.New("admitted synthesis selection lacks its template")
	}
	provider := scope[executionProviderKey]
	account := scope[executionAccountKey]
	spendRoute := scope[executionRouteKey]
	if provider == "" || account == "" || spendRoute == "" {
		return identity, errors.New("admitted synthesis selection lacks verified execution identity evidence")
	}
	argv, err := synthesisCommandArgv(ctx, host, req, selection)
	if err != nil {
		return identity, err
	}
	model, err := synthesisModelFromArgv(argv)
	if err != nil {
		return identity, err
	}
	identity = engine.ExecutionIdentity{Provider: provider, Account: account, Model: model, Route: spendRoute, Template: selection.Template}
	if !identity.Complete() {
		return identity, errors.New("admitted synthesis execution identity is incomplete")
	}
	return identity, nil
}

func executionEvidenceFromAdmissionAttempt(raw string) (engine.ExecutionIdentity, error) {
	var identity engine.ExecutionIdentity
	fields := map[string]string{}
	if raw == "" || json.Unmarshal([]byte(raw), &fields) != nil {
		return identity, errors.New("admission journal is not usable")
	}
	identity = engine.ExecutionIdentity{Provider: fields[executionProviderKey], Account: fields[executionAccountKey], Model: fields[executionModelKey], Route: fields[executionRouteKey], Template: fields[executionTemplateKey]}
	if !identity.Complete() {
		return identity, errors.New("admission journal lacks the admitted synthesis execution identity")
	}
	return identity, nil
}

func exactBackendExecutionIdentity(backend engine.Backend, admitted engine.ExecutionIdentity) error {
	declaring, ok := backend.(engine.IdentityBackend)
	if !ok {
		return errors.New("routine synthesis backend does not declare its execution identity")
	}
	declared := declaring.BackendExecutionIdentity()
	if !declared.Complete() {
		return errors.New("routine synthesis backend execution identity is incomplete")
	}
	if declared != admitted {
		return fmt.Errorf("routine synthesis backend execution identity does not match the admitted selection: backend provider/account/model/route/template do not exactly agree")
	}
	return nil
}
