package service

import "strings"

const (
	EnabledStateEnabled       = "enabled"
	EnabledStateDisabled      = "disabled"
	EnabledStateNotApplicable = "not_applicable"
	EnabledStateUnknown       = "unknown"
)

// SupervisorStatus is the platform-neutral service state reported by the CLI
// and diagnostics. Running means the supervisor believes the host process is
// active; socket reachability is probed separately.
type SupervisorStatus struct {
	Platform           string   `json:"platform"`
	Label              string   `json:"label"`
	DefinitionPath     string   `json:"definition_path,omitempty"`
	Configured         bool     `json:"configured"`
	Loaded             bool     `json:"loaded"`
	Running            bool     `json:"running"`
	Enabled            string   `json:"enabled"`
	Linger             string   `json:"linger"`
	State              string   `json:"state"`
	Detail             string   `json:"detail,omitempty"`
	SessionRequirement string   `json:"session_requirement"`
	Prerequisites      []string `json:"prerequisites"`
}

func darwinPrerequisites() []string {
	return []string{
		"launchd user agents run only after the owning user logs in to a graphical Aqua session",
		"after a reboot, including a FileVault reboot, the user must log in before the agent can start",
		"logging out removes the user GUI session; log back in and run sum host start or let RunAtLoad start the agent",
		"a detached shell process is not a supported supervisor and does not survive logout or reboot",
	}
}

func linuxPrerequisites() []string {
	return []string{
		"enable the unit with sum host setup or systemctl --user enable so it starts when the user manager starts",
		"run loginctl enable-linger USER for the service to start at boot and remain running after logout without an interactive login",
		"without linger, the user service normally stops at the last logout and starts again only after login",
		"a detached shell process is not a supported supervisor and can be killed at logout by KillUserProcesses=yes and never survives reboot",
	}
}

func parseLaunchdPrint(output string) (loaded, running bool, state string) {
	state = "unknown"
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "state =") {
			value := strings.TrimSpace(strings.TrimPrefix(line, "state ="))
			if value != "" {
				state = value
			}
		}
		if strings.HasPrefix(line, "pid =") {
			value := strings.TrimSpace(strings.TrimPrefix(line, "pid ="))
			if value != "" && value != "0" {
				running = true
			}
		}
	}
	loaded = true
	if running && state == "unknown" {
		state = "running"
	}
	return loaded, running, state
}

func parseSystemdActive(output string) (running bool, state string) {
	state = strings.TrimSpace(output)
	if state == "" {
		state = "unknown"
	}
	return state == "active", state
}

func parseLinger(output string) string {
	switch strings.ToLower(strings.TrimSpace(output)) {
	case "yes", "1", "true", "enabled":
		return "enabled"
	case "no", "0", "false", "disabled":
		return "disabled"
	default:
		return "unknown"
	}
}
