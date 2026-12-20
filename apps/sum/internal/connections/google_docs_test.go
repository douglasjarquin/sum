package connections

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/googletest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func executeGoogleDocsRead(t *testing.T, client *http.Client, serverURL, input string, credential auth.Credential) (jsontext.Value, *ActionError) {
	t.Helper()
	adapter := DefaultAdapters(client)["google"]
	connection := store.Connection{Provider: "google", ServerURL: serverURL}
	return adapter.Execute(t.Context(), ExecuteRequest{Connection: connection, ActionID: "google.docs.read", Payload: jsontext.Value(input), Credential: credential})
}

func TestGoogleDocsReadNormalizesPublishedDocumentShape(t *testing.T) {
	var mu sync.Mutex
	var requests []*http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Clone(r.Context()))
		mu.Unlock()
		if !googletest.ServeDocument(w, r) {
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	for _, input := range []string{`{"document_id":"doc-1"}`, `{"doc_id":"doc-1"}`} {
		output, actionErr := executeGoogleDocsRead(t, server.Client(), server.URL, input, auth.Credential{AccessToken: "access-token"})
		if actionErr != nil {
			t.Fatalf("docs read %s: %+v", input, actionErr)
		}
		want, err := json.Marshal(googleDocsReadOutput{DocumentID: googletest.DocumentID, Title: googletest.DocumentTitle, RevisionID: googletest.DocumentRevisionID, Text: googletest.DocumentText})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(output, want) {
			t.Fatalf("docs read %s output\n got %s\nwant %s", input, output, want)
		}
	}
	if len(requests) != 2 {
		t.Fatalf("docs read sent %d requests, want 2", len(requests))
	}
	for _, request := range requests {
		query := request.URL.Query()
		if request.Method != http.MethodGet || request.URL.Path != googletest.DocumentPath || query.Get("includeTabsContent") != "true" || query.Get("suggestionsViewMode") != "PREVIEW_WITHOUT_SUGGESTIONS" || query.Get("fields") != googleDocsReadFields || len(query) != 3 {
			t.Fatalf("docs read request %s %s", request.Method, request.URL.RequestURI())
		}
		if request.Header.Get("Authorization") != "Bearer access-token" {
			t.Fatalf("docs read request carried authorization %q", request.Header.Get("Authorization"))
		}
	}
}

// The default Google connection server is the API root that publishes Drive
// and the OAuth userinfo endpoint; Docs reads must leave it for the Docs
// service endpoint while Drive searches stay on it.
func TestGoogleConnectionDefaultRootRoutesDocsToPublishedServiceEndpoint(t *testing.T) {
	var mu sync.Mutex
	var urls []string
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		mu.Lock()
		urls = append(urls, request.URL.Scheme+"://"+request.URL.Host+request.URL.Path)
		mu.Unlock()
		body := []byte(`{"files":[]}`)
		if strings.HasPrefix(request.URL.Path, "/v1/documents/") {
			body = googletest.Document()
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
	})}
	if _, actionErr := executeGoogleDocsRead(t, client, "https://www.googleapis.com", `{"document_id":"doc-1"}`, auth.Credential{AccessToken: "access-token"}); actionErr != nil {
		t.Fatalf("docs read through the default root: %+v", actionErr)
	}
	adapter := DefaultAdapters(client)["google"]
	connection := store.Connection{Provider: "google", ServerURL: "https://www.googleapis.com"}
	if _, actionErr := adapter.Execute(t.Context(), ExecuteRequest{Connection: connection, ActionID: "google.drive.search", Payload: jsontext.Value(`{"query":"brief"}`), Credential: auth.Credential{AccessToken: "access-token"}}); actionErr != nil {
		t.Fatalf("drive search through the default root: %+v", actionErr)
	}
	want := []string{"https://docs.googleapis.com/v1/documents/doc-1", "https://www.googleapis.com/drive/v3/files"}
	if strings.Join(urls, " ") != strings.Join(want, " ") {
		t.Fatalf("google request endpoints %v, want %v", urls, want)
	}
	for serverURL, want := range map[string]string{
		"https://www.googleapis.com":     "https://docs.googleapis.com",
		"https://www.googleapis.com/":    "https://docs.googleapis.com",
		"https://WWW.googleapis.com":     "https://docs.googleapis.com",
		"https://www.googleapis.com:443": "https://docs.googleapis.com",
		"https://proxy.example.test":     "https://proxy.example.test",
		"http://127.0.0.1:8080/google":   "http://127.0.0.1:8080/google",
	} {
		if got := googleDocsBaseURL(serverURL); got != want {
			t.Fatalf("googleDocsBaseURL(%q) = %q, want %q", serverURL, got, want)
		}
	}
}

func TestGoogleDocsReadNormalizationEdgeCases(t *testing.T) {
	serve := func(t *testing.T, body string) *httptest.Server {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(server.Close)
		return server
	}
	t.Run("nested tables and absent revision", func(t *testing.T) {
		body := `{"documentId":"doc-1","title":"Nested","tabs":[{"documentTab":{"body":{"content":[` +
			`{"sectionBreak":{}},` +
			`{"table":{"tableRows":[{"tableCells":[{"content":[{"paragraph":{"elements":[{"textRun":{"content":"outer\n"}}]}},` +
			`{"table":{"tableRows":[{"tableCells":[{"content":[{"paragraph":{"elements":[{"textRun":{"content":"inner\n"}},{"inlineObjectElement":{"inlineObjectId":"kix.1"}}]}}]}]}]}}]}]}]}},` +
			`{"paragraph":{"elements":[{"pageBreak":{}},{"textRun":{"content":"after\n"}}]}}]}}}]}`
		server := serve(t, body)
		output, actionErr := executeGoogleDocsRead(t, server.Client(), server.URL, `{"document_id":"doc-1"}`, auth.Credential{AccessToken: "access-token"})
		if actionErr != nil {
			t.Fatal(actionErr)
		}
		if string(output) != `{"document_id":"doc-1","title":"Nested","revision_id":"","text":"outer\ninner\nafter\n"}` {
			t.Fatalf("nested output %s", output)
		}
	})
	t.Run("text runs that reassemble a credential are redacted", func(t *testing.T) {
		body := `{"documentId":"doc-1","title":"Leak","tabs":[{"documentTab":{"body":{"content":[{"paragraph":{"elements":[{"textRun":{"content":"token secret-acc"}},{"textRun":{"content":"ess-token end\n"}}]}}]}}}]}`
		server := serve(t, body)
		output, actionErr := executeGoogleDocsRead(t, server.Client(), server.URL, `{"document_id":"doc-1"}`, auth.Credential{AccessToken: "secret-access-token"})
		if actionErr != nil {
			t.Fatal(actionErr)
		}
		if strings.Contains(string(output), "secret-access-token") || !strings.Contains(string(output), "[redacted]") {
			t.Fatalf("reassembled credential was not redacted: %s", output)
		}
	})
	for _, failure := range []struct {
		name, body, message string
	}{
		{"invented text shape", `{"text":"scheduled source"}`, "does not describe the requested document"},
		{"different document", `{"documentId":"doc-2","title":"Other","tabs":[{"documentTab":{"body":{"content":[]}}}]}`, "does not describe the requested document"},
		{"legacy body without tabs", `{"documentId":"doc-1","title":"Legacy","body":{"content":[{"paragraph":{"elements":[{"textRun":{"content":"x\n"}}]}}]}}`, "carries no tab content"},
		{"not an object", `[]`, "is not a document resource"},
	} {
		t.Run(failure.name, func(t *testing.T) {
			server := serve(t, failure.body)
			output, actionErr := executeGoogleDocsRead(t, server.Client(), server.URL, `{"document_id":"doc-1"}`, auth.Credential{AccessToken: "access-token"})
			if actionErr == nil || actionErr.Kind != "failed" || actionErr.Class != "" || !strings.Contains(actionErr.Message, failure.message) || output != nil {
				t.Fatalf("%s: output %s error %+v", failure.name, output, actionErr)
			}
		})
	}
}
