package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/route"
)

// routeInterpreter records the qualified route resolver interpreter for a service that selects workers through a helper checkout.
// A supervised host does not inherit the setup shell's PATH, so it must not rediscover python3 on its own.
func routeInterpreter(helper string) (string, error) {
	if helper == "" {
		return "", nil
	}
	python, err := route.ResolvePython()
	if err == nil {
		var found route.Interpreter
		if found, err = route.QualifyPython(context.Background(), python); err == nil {
			return found.Path, nil
		}
	}
	return "", fmt.Errorf("record the route interpreter for SUM_HELPER_CHECKOUT: %w; set %s to an absolute Python 3.11+ interpreter and rerun sum host setup", err, route.PythonEnv)
}

func validateServiceEnvironment(values ...string) error {
	for _, value := range values {
		if strings.ContainsAny(value, "\x00\r\n") {
			return errors.New("service environment values must not contain line breaks")
		}
	}
	return nil
}

func environmentValue(value string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(value)
}

func systemdEnvironment(key, value string) string {
	return "Environment=\"" + key + "=" + environmentValue(value) + "\""
}

func linuxUnit(executable, state, checkout, python, pin, hooks, grants, accounts, remainder string) string {
	command := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`).Replace(executable)
	return "[Unit]\nDescription=Sum Thread host\n\n[Service]\n" + systemdEnvironment("SUM_STATE_DIR", state) + "\n" + systemdEnvironment("SUM_HELPER_CHECKOUT", checkout) + "\n" + systemdEnvironment(route.PythonEnv, python) + "\n" + systemdEnvironment("SUM_JUDGE_PIN", pin) + "\n" + systemdEnvironment("SUM_JUDGE_HOOKS", hooks) + "\n" + systemdEnvironment("SUM_JUDGMENT_GRANTS", grants) + "\n" + systemdEnvironment("SUM_ACCOUNT_EVIDENCE", accounts) + "\n" + systemdEnvironment("SUM_REMAINDER_BIN", remainder) + "\nExecStart=\"" + command + "\" host run\nRestart=on-failure\nRestartSec=2\nUMask=0077\nStandardOutput=journal\nStandardError=journal\nSyslogIdentifier=sum-thread-host\n\n[Install]\nWantedBy=default.target\n"
}
