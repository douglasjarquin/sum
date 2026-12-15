package connections

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestGoogleDriveExecuteRejectsUnsafeFolderID(t *testing.T) {
	calls := atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	adapter := DefaultAdapters(server.Client())["google"]
	connection := store.Connection{Provider: "google", ServerURL: server.URL}
	for _, folderID := range []string{`folder-1' or '1'='1`, `folder-1\`} {
		payload, err := json.Marshal(map[string]string{"query": "design", "folder_id": folderID})
		if err != nil {
			t.Fatal(err)
		}
		_, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: connection, ActionID: "google.drive.search", Payload: jsontext.Value(payload), Credential: auth.Credential{AccessToken: "access-token"}})
		if actionErr == nil || actionErr.Kind != "failed" || !strings.Contains(actionErr.Message, "unsafe") {
			t.Fatalf("unsafe folder id %q reached execution: %+v", folderID, actionErr)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("unsafe folder ids reached the provider %d times", calls.Load())
	}
}
