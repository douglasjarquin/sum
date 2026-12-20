package service

import (
	"bytes"
	"encoding/xml"
	"path/filepath"

	"github.com/douglasjarquin/sum/apps/sum/internal/route"
)

func xmlEscape(value string) string {
	var escaped bytes.Buffer
	_ = xml.EscapeText(&escaped, []byte(value))
	return escaped.String()
}

func darwinPlist(name, executable, state, helper, python, pin, hooks, grants, accounts, remainder string) string {
	logDir := filepath.Join(state, "sum", "logs")
	stdout := xmlEscape(filepath.Join(logDir, "host.out.log"))
	stderr := xmlEscape(filepath.Join(logDir, "host.err.log"))
	return xml.Header + `<plist version="1.0"><dict><key>Label</key><string>` + xmlEscape(name) + `</string><key>ProgramArguments</key><array><string>` + xmlEscape(executable) + `</string><string>host</string><string>run</string></array><key>EnvironmentVariables</key><dict><key>SUM_STATE_DIR</key><string>` + xmlEscape(state) + `</string><key>SUM_HELPER_CHECKOUT</key><string>` + xmlEscape(helper) + `</string><key>` + route.PythonEnv + `</key><string>` + xmlEscape(python) + `</string><key>SUM_JUDGE_PIN</key><string>` + xmlEscape(pin) + `</string><key>SUM_JUDGE_HOOKS</key><string>` + xmlEscape(hooks) + `</string><key>SUM_JUDGMENT_GRANTS</key><string>` + xmlEscape(grants) + `</string><key>SUM_ACCOUNT_EVIDENCE</key><string>` + xmlEscape(accounts) + `</string><key>SUM_REMAINDER_BIN</key><string>` + xmlEscape(remainder) + `</string></dict><key>RunAtLoad</key><true/><key>KeepAlive</key><true/><key>ProcessType</key><string>Background</string><key>StandardOutPath</key><string>` + stdout + `</string><key>StandardErrorPath</key><string>` + stderr + `</string></dict></plist>`
}
