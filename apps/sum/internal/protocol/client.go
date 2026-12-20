package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
)

type Rejection struct {
	Message string
	Kind    string
}

func (r *Rejection) Error() string { return r.Message }

// Call opens one local connection for one request and returns the host response.
func Call(ctx context.Context, socket string, req Request) (Response, error) {
	var result Response
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return result, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	req.Version = Version
	if err = json.NewEncoder(conn).Encode(req); err != nil {
		return result, err
	}
	if err = json.NewDecoder(conn).Decode(&result); err != nil {
		return result, err
	}
	if result.Version != Version {
		return result, errors.New("unsupported host protocol version")
	}
	if result.Error != "" {
		return result, &Rejection{Message: result.Error, Kind: result.ErrorKind}
	}
	if req.Command == "attach-worker" && (result.Attach == "" || !filepath.IsAbs(result.AttachSocket)) {
		return result, errors.New("host did not return a verified absolute HC attach socket")
	}
	if req.Command == "read-worker" && result.Screen == nil {
		return result, errors.New("host did not return the worker screen")
	}
	return result, nil
}
