package route

// PreservedProfiles are the five existing worker identities.
// The app records and checks them. It does not redefine their commands.
var PreservedProfiles = []string{
	"codex-astra-62-med-fast",
	"devin-swe2-high",
	"devin-swe21-high",
	"grok-4-7-high",
	"grok-4-7-high-worker",
}

const (
	ReviewerProfile = "grok-4-7-high"
	WorkerProfile   = "grok-4-7-high-worker"
)

const (
	PreferIncluded = "balance-included-capacity"
	PreferReset    = "use-before-reset"
	PreferStanding = "preserve-preferred-capacity"
)

func KnownPreference(name string) bool {
	switch name {
	case "", PreferIncluded, PreferReset, PreferStanding:
		return true
	default:
		return false
	}
}

func PreservedHarness(profile string) (string, bool) {
	switch profile {
	case "codex-astra-62-med-fast":
		return "codex", true
	case "devin-swe2-high", "devin-swe21-high":
		return "devin", true
	case ReviewerProfile, WorkerProfile:
		return "grok", true
	default:
		return "", false
	}
}
