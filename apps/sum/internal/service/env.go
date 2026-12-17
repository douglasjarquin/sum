package service

import (
	"errors"
	"strings"
)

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

func linuxUnit(executable, state, checkout, pin, hooks, grants, accounts string) string {
	command := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`).Replace(executable)
	return "[Unit]\nDescription=Sum Thread host\n\n[Service]\n" + systemdEnvironment("SUM_STATE_DIR", state) + "\n" + systemdEnvironment("SUM_HELPER_CHECKOUT", checkout) + "\n" + systemdEnvironment("SUM_JUDGE_PIN", pin) + "\n" + systemdEnvironment("SUM_JUDGE_HOOKS", hooks) + "\n" + systemdEnvironment("SUM_JUDGMENT_GRANTS", grants) + "\n" + systemdEnvironment("SUM_ACCOUNT_EVIDENCE", accounts) + "\nExecStart=\"" + command + "\" host run\nRestart=on-failure\nRestartSec=2\nUMask=0077\nStandardOutput=journal\nStandardError=journal\nSyslogIdentifier=sum-thread-host\n\n[Install]\nWantedBy=default.target\n"
}
