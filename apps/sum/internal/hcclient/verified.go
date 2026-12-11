package hcclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
)

// CoreIdentity identifies the core that accepted an operation, not its socket or display name.
type CoreIdentity struct {
	ID         string
	Generation int
}

var ErrNotSubmitted = errors.New("HC operation was not submitted")

type VerifiedConn struct {
	conn       net.Conn
	socket     string
	reader     *bufio.Reader
	identity   CoreIdentity
	methods    map[string]bool
	stopCancel func() bool
	nextID     int
}

// DialVerified connects only to the given local socket. An empty expected identity is
// allowed only for collecting the pre-dispatch identity; operations require a match.
func DialVerified(ctx context.Context, socket string, expected CoreIdentity) (*VerifiedConn, error) {
	if socket == "" {
		return nil, errors.New("HC socket is not bound")
	}
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	v := &VerifiedConn{conn: c, socket: socket, reader: bufio.NewReader(c)}
	v.stopCancel = context.AfterFunc(ctx, func() { _ = c.Close() })
	if deadline, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(deadline)
	}
	var hello struct {
		Generation int    `json:"generation"`
		Version    string `json:"version"`
		Framed     bool   `json:"framed"`
		Core       struct {
			ID string `json:"id"`
		} `json:"core"`
		Methods []string `json:"methods"`
	}
	if err = v.call("hello", map[string]any{"generation": 1}, &hello); err != nil {
		v.Close()
		return nil, err
	}
	parts := strings.Split(hello.Version, ".")
	versionOK := false
	if len(parts) == 3 {
		major, e1 := strconv.Atoi(parts[0])
		minor, e2 := strconv.Atoi(parts[1])
		patch, e3 := strconv.Atoi(parts[2])
		versionOK = e1 == nil && e2 == nil && e3 == nil && major >= 0 && minor >= 0 && patch >= 0 && (major > 0 || minor > 1 || (minor == 1 && patch >= 14))
	}
	if hello.Framed || !versionOK || hello.Generation != 1 || hello.Core.ID == "" || (expected.ID != "" && (expected.ID != hello.Core.ID || expected.Generation != hello.Generation)) || (expected.ID == "" && expected.Generation != 0) {
		v.Close()
		return nil, errors.New("HC core identity or generation mismatch")
	}
	v.identity = CoreIdentity{ID: hello.Core.ID, Generation: hello.Generation}
	v.methods = make(map[string]bool, len(hello.Methods))
	for _, method := range hello.Methods {
		v.methods[method] = true
	}
	return v, nil
}
func (v *VerifiedConn) Identity() CoreIdentity { return v.identity }
func (v *VerifiedConn) Socket() string         { return v.socket }
func (v *VerifiedConn) Close() error {
	if v.stopCancel != nil {
		v.stopCancel()
	}
	return v.conn.Close()
}

// Call uses this verified connection once; a lost response is never retried.
func (v *VerifiedConn) Call(expected CoreIdentity, method string, params any, result any) error {
	if expected.ID == "" || expected != v.identity {
		return fmt.Errorf("%w: no matching core binding", ErrNotSubmitted)
	}
	switch method {
	case "terminal.get", "terminal.run", "terminal.read", "terminal.send", "terminal.keys", "terminal.interrupt", "terminal.kill":
	default:
		return fmt.Errorf("%w: unsupported HC operation", ErrNotSubmitted)
	}
	if !v.methods[method] {
		return fmt.Errorf("%w: unsupported HC operation", ErrNotSubmitted)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("%w: invalid HC parameters", ErrNotSubmitted)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return fmt.Errorf("%w: invalid HC parameters", ErrNotSubmitted)
	}
	if on, ok := fields["on"]; ok && string(on) != "null" && string(on) != `""` {
		return fmt.Errorf("%w: remote HC route is not bound", ErrNotSubmitted)
	}
	if parent, ok := fields["parent"]; ok && string(parent) != "null" {
		var name string
		if json.Unmarshal(parent, &name) != nil || strings.Contains(name, "/") {
			return fmt.Errorf("%w: remote HC parent is not bound", ErrNotSubmitted)
		}
	}
	if terminal, ok := fields["terminal"]; ok {
		var name string
		if json.Unmarshal(terminal, &name) != nil || name == "" || strings.Contains(name, "/") {
			return fmt.Errorf("%w: remote HC terminal is not bound", ErrNotSubmitted)
		}
	}
	err = v.call(method, params, result)
	if err != nil {
		_ = v.Close()
	}
	return err
}
func (v *VerifiedConn) call(method string, params any, result any) error {
	v.nextID++
	request := struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{"2.0", v.nextID, method, params}
	b, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("%w: invalid HC request", ErrNotSubmitted)
	}
	b = append(b, '\n')
	n, err := v.conn.Write(b)
	if err != nil {
		return err
	}
	if n != len(b) {
		return io.ErrShortWrite
	}
	var line []byte
	for {
		part, readErr := v.reader.ReadSlice('\n')
		if len(line)+len(part) > 8*1024*1024 {
			return errors.New("HC response too large")
		}
		line = append(line, part...)
		if readErr == nil {
			break
		}
		if !errors.Is(readErr, bufio.ErrBufferFull) {
			return readErr
		}
	}
	var reply struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      int             `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(line, &reply) != nil || reply.JSONRPC != "2.0" || reply.ID != v.nextID {
		return errors.New("invalid HC response")
	}
	if len(reply.Error) > 0 && string(reply.Error) != "null" {
		return fmt.Errorf("HC operation refused: %s", reply.Error)
	}
	if len(reply.Result) == 0 || string(reply.Result) == "null" {
		return io.ErrUnexpectedEOF
	}
	return json.Unmarshal(reply.Result, result)
}
