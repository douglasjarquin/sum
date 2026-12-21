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

// wantGoogleDocsReadFields is the documents.get field mask google.docs.read
// must send, written out here rather than taken from the implementation so
// that dropping or renaming a selection fails this test.
const wantGoogleDocsReadFields = "documentId,title,revisionId,tabs(childTabs,documentTab.body.content(paragraph.elements.textRun.content,table,tableOfContents))"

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
		if request.Method != http.MethodGet || request.URL.Path != googletest.DocumentPath || query.Get("includeTabsContent") != "true" || query.Get("suggestionsViewMode") != "PREVIEW_WITHOUT_SUGGESTIONS" || query.Get("fields") != wantGoogleDocsReadFields || len(query) != 3 {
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
			projected, err := googletest.ProjectDocument(request.URL.Query().Get("fields"))
			if err != nil {
				return nil, err
			}
			body = projected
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
	for _, valid := range []struct {
		name, body, want string
	}{
		{
			"masked empty elements and absent revision",
			`{"documentId":"doc-1","title":"Masked","tabs":[{"documentTab":{"body":{"content":[{},{"paragraph":{"elements":[{"textRun":{"content":"Owner: "}},{},{"textRun":{"content":"\n"}}]}}]}},"childTabs":[{"documentTab":{"body":{"content":[{},{"tableOfContents":{}}]}}}]}]}`,
			`{"document_id":"doc-1","title":"Masked","revision_id":"","text":"Owner: \n"}`,
		},
		{
			"valid empty content",
			`{"documentId":"doc-1","title":"Empty","revisionId":"rev-1","tabs":[{"documentTab":{"body":{"content":[]}}},{"documentTab":{"body":{"content":[{}]}}}]}`,
			`{"document_id":"doc-1","title":"Empty","revision_id":"rev-1","text":""}`,
		},
	} {
		t.Run(valid.name, func(t *testing.T) {
			server := serve(t, valid.body)
			output, actionErr := executeGoogleDocsRead(t, server.Client(), server.URL, `{"document_id":"doc-1"}`, auth.Credential{AccessToken: "access-token"})
			if actionErr != nil || string(output) != valid.want {
				t.Fatalf("%s: output %s error %+v", valid.name, output, actionErr)
			}
		})
	}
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
		{"null tabs", `{"documentId":"doc-1","tabs":null}`, "malformed"},
		{"tabs not an array", `{"documentId":"doc-1","tabs":{}}`, "malformed"},
		{"title not a string", `{"documentId":"doc-1","title":7,"tabs":[` + googleTestTab + `]}`, "not a document resource"},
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

// googleTestTab is a well-formed masked tab whose body holds one paragraph.
const googleTestTab = `{"documentTab":{"body":{"content":[{},{"paragraph":{"elements":[{"textRun":{"content":"kept\n"}}]}}]}}}`

// Every container on the path to a text run must be present and well formed.
// A malformed tab, body, element, table, or table of contents anywhere in the
// tree fails the whole read, even beside valid text, so a routine never
// writes a brief built from a response the read detected as malformed.
func TestGoogleDocsReadRejectsMalformedTabStructure(t *testing.T) {
	element := func(element string) string {
		return `{"documentTab":{"body":{"content":[{"paragraph":{"elements":[{"textRun":{"content":"kept\n"}}]}},` + element + `]}}}`
	}
	paragraph := func(elements string) string { return element(`{"paragraph":{"elements":[` + elements + `]}}`) }
	for _, malformed := range []struct{ name, tabs string }{
		{"null root tab", `[null]`},
		{"empty root tab", `[{}]`},
		{"root tab not an object", `["tab"]`},
		{"null document tab", `[{"documentTab":null}]`},
		{"document tab without body", `[{"documentTab":{}}]`},
		{"null body", `[{"documentTab":{"body":null}}]`},
		{"body without content", `[{"documentTab":{"body":{}}}]`},
		{"null content", `[{"documentTab":{"body":{"content":null}}}]`},
		{"content not an array", `[{"documentTab":{"body":{"content":{}}}}]`},
		{"malformed root tab after valid text", `[` + googleTestTab + `,{"documentTab":{}}]`},
		{"null child tab beside valid text", `[` + googleTestTab[:len(googleTestTab)-1] + `,"childTabs":[null]}]`},
		{"empty child tab beside valid text", `[` + googleTestTab[:len(googleTestTab)-1] + `,"childTabs":[{}]}]`},
		{"null child tabs", `[` + googleTestTab[:len(googleTestTab)-1] + `,"childTabs":null}]`},
		{"grandchild without body", `[` + googleTestTab[:len(googleTestTab)-1] + `,"childTabs":[` + googleTestTab[:len(googleTestTab)-1] + `,"childTabs":[{"documentTab":{}}]}]}]`},
		{"null structural element", `[` + element(`null`) + `]`},
		{"null paragraph", `[` + element(`{"paragraph":null}`) + `]`},
		{"paragraph without elements", `[` + element(`{"paragraph":{}}`) + `]`},
		{"null paragraph element", `[` + paragraph(`null`) + `]`},
		{"null text run", `[` + paragraph(`{"textRun":null}`) + `]`},
		{"text run without content", `[` + paragraph(`{"textRun":{}}`) + `]`},
		{"two structural kinds", `[` + element(`{"paragraph":{"elements":[]},"table":{"tableRows":[]}}`) + `]`},
		{"null table", `[` + element(`{"table":null}`) + `]`},
		{"table without rows", `[` + element(`{"table":{}}`) + `]`},
		{"null table row", `[` + element(`{"table":{"tableRows":[null]}}`) + `]`},
		{"row without cells", `[` + element(`{"table":{"tableRows":[{}]}}`) + `]`},
		{"null table cell", `[` + element(`{"table":{"tableRows":[{"tableCells":[null]}]}}`) + `]`},
		{"cell without content", `[` + element(`{"table":{"tableRows":[{"tableCells":[{}]}]}}`) + `]`},
		{"malformed nested table cell", `[` + element(`{"table":{"tableRows":[{"tableCells":[{"content":[{"table":{"tableRows":[{"tableCells":[{"content":[null]}]}]}}]}]}]}}`) + `]`},
		{"null table of contents", `[` + element(`{"tableOfContents":null}`) + `]`},
		{"malformed table of contents entry", `[` + element(`{"tableOfContents":{"content":[{"paragraph":{}}]}}`) + `]`},
	} {
		t.Run(malformed.name, func(t *testing.T) {
			body := `{"documentId":"doc-1","title":"Malformed","tabs":` + malformed.tabs + `}`
			if !jsontext.Value(body).IsValid() {
				t.Fatalf("test body is not valid JSON: %s", body)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			output, actionErr := executeGoogleDocsRead(t, server.Client(), server.URL, `{"document_id":"doc-1"}`, auth.Credential{AccessToken: "access-token"})
			if actionErr == nil || actionErr.Kind != "failed" || actionErr.Class != "" || !strings.Contains(actionErr.Message, "malformed") || output != nil {
				t.Fatalf("%s: output %s error %+v", malformed.name, output, actionErr)
			}
		})
	}
}

// Google's Document reference marks these members of StructuralElement and
// ParagraphElement as mutually exclusive ("At most one of the fields will be
// set in a response"). They are stated here from the reference, independently
// of the implementation, with a minimal valid value for each, so a member the
// walk forgets fails this test. Tab's union has one member, documentTab.
// https://developers.google.com/workspace/docs/api/reference/rest/v1/documents#StructuralElement
// https://developers.google.com/workspace/docs/api/reference/rest/v1/documents#ParagraphElement
var (
	referenceStructuralElementMembers = map[string]struct{ value, text string }{
		"paragraph":       {`{"elements":[{"textRun":{"content":"p\n"}}]}`, "p\n"},
		"sectionBreak":    {`{"sectionStyle":{"sectionType":"CONTINUOUS"}}`, ""},
		"table":           {`{"tableRows":[{"tableCells":[{"content":[{"paragraph":{"elements":[{"textRun":{"content":"t\n"}}]}}]}]}]}`, "t\n"},
		"tableOfContents": {`{"content":[{"paragraph":{"elements":[{"textRun":{"content":"c\n"}}]}}]}`, "c\n"},
	}
	referenceParagraphElementMembers = map[string]struct{ value, text string }{
		"textRun":             {`{"content":"r"}`, "r"},
		"autoText":            {`{}`, ""},
		"pageBreak":           {`{}`, ""},
		"columnBreak":         {`{}`, ""},
		"footnoteReference":   {`{}`, ""},
		"horizontalRule":      {`{}`, ""},
		"equation":            {`{}`, ""},
		"inlineObjectElement": {`{}`, ""},
		"person":              {`{}`, ""},
		"richLink":            {`{}`, ""},
		"dateElement":         {`{}`, ""},
		"dropdown":            {`{}`, ""},
	}
)

// googleUnionPlacements put one structural element where Google returns it
// masked (the root body) and where the request selects it whole (a child tab,
// a table cell, and a table of contents), with the text the rest of the
// document contributes before it.
var googleUnionPlacements = []struct{ name, prefix, before, after string }{
	{"root body", "", `[{"documentTab":{"body":{"content":[`, `]}}}]`},
	{"child tab", "kept\n", `[` + googleTestTab[:len(googleTestTab)-1] + `,"childTabs":[{"tabProperties":{"tabId":"t.1"},"documentTab":{"body":{"content":[{"startIndex":0,"endIndex":1,"sectionBreak":{}},`, `]}}}]}]`},
	{"table cell", "", `[{"documentTab":{"body":{"content":[{"table":{"tableRows":[{"tableCells":[{"content":[`, `]}]}]}}]}}}]`},
	{"table of contents", "", `[{"documentTab":{"body":{"content":[{"tableOfContents":{"content":[`, `]}}]}}}]`},
}

func normalizeGoogleUnionCase(t *testing.T, tabs string) (string, *ActionError) {
	t.Helper()
	body := `{"documentId":"doc-1","title":"Union","tabs":` + tabs + `}`
	if !jsontext.Value(body).IsValid() {
		t.Fatalf("test body is not valid JSON: %s", body)
	}
	output, actionErr := normalizeGoogleDocument(jsontext.Value(body), "doc-1")
	if actionErr != nil {
		if output != nil {
			t.Fatalf("failed read returned output %s", output)
		}
		return "", actionErr
	}
	var decoded googleDocsReadOutput
	if err := json.Unmarshal(output, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded.Text, nil
}

// Each union member the reference lists is accepted alone with its text, and
// rejected when null, not an object, or beside another member of the same
// union, wherever the element sits. A member the reference does not list is
// ignored, as the root field mask would drop it anyway, so the walk treats an
// element the same at every depth. A tab without its only member,
// documentTab, still fails, because skipping it would drop a whole tab.
func TestGoogleDocsReadEnforcesReferenceUnionMembership(t *testing.T) {
	wantMalformed := func(t *testing.T, tabs string) {
		t.Helper()
		text, actionErr := normalizeGoogleUnionCase(t, tabs)
		if actionErr == nil || actionErr.Kind != "failed" || actionErr.Class != "" || !strings.Contains(actionErr.Message, "malformed") {
			t.Errorf("read succeeded with text %q or failed wrongly %+v for tabs %s", text, actionErr, tabs)
		}
	}
	wantText := func(t *testing.T, tabs, want string) {
		t.Helper()
		text, actionErr := normalizeGoogleUnionCase(t, tabs)
		if actionErr != nil || text != want {
			t.Errorf("text %q error %+v, want %q for tabs %s", text, actionErr, want, tabs)
		}
	}
	paragraphOf := func(element string) string { return `{"paragraph":{"elements":[` + element + `]}}` }
	for _, placement := range googleUnionPlacements {
		place := func(element string) string { return placement.before + element + placement.after }
		t.Run(placement.name, func(t *testing.T) {
			for member, valid := range referenceStructuralElementMembers {
				wantText(t, place(`{"startIndex":1,"endIndex":2,"`+member+`":`+valid.value+`}`), placement.prefix+valid.text)
				wantMalformed(t, place(`{"`+member+`":null}`))
				wantMalformed(t, place(`{"`+member+`":"`+member+`"}`))
				for other, otherValid := range referenceStructuralElementMembers {
					if other != member {
						wantMalformed(t, place(`{"`+member+`":`+valid.value+`,"`+other+`":`+otherValid.value+`}`))
					}
				}
			}
			for member, valid := range referenceParagraphElementMembers {
				wantText(t, place(paragraphOf(`{"startIndex":1,"endIndex":2,"`+member+`":`+valid.value+`}`)), placement.prefix+valid.text)
				wantMalformed(t, place(paragraphOf(`{"`+member+`":null}`)))
				wantMalformed(t, place(paragraphOf(`{"`+member+`":[]}`)))
				for other, otherValid := range referenceParagraphElementMembers {
					if other != member {
						wantMalformed(t, place(paragraphOf(`{"`+member+`":`+valid.value+`,"`+other+`":`+otherValid.value+`}`)))
					}
				}
			}
			// Elements with no known member: the masked {} and an unknown member.
			wantText(t, place(`{}`), placement.prefix)
			wantText(t, place(`{"startIndex":1,"endIndex":2,"futureElement":{"content":"x\n"}}`), placement.prefix)
			wantText(t, place(`{"futureElement":{},"paragraph":{"elements":[{"futureRun":{"content":"x"}},{"textRun":{"content":"p\n"},"futureRun":{}}]}}`), placement.prefix+"p\n")
		})
	}
	t.Run("tab without documentTab", func(t *testing.T) {
		wantMalformed(t, `[{"tabProperties":{"tabId":"t.0"},"futureTab":{"body":{"content":[]}}}]`)
		wantMalformed(t, `[`+googleTestTab[:len(googleTestTab)-1]+`,"childTabs":[{"tabProperties":{"tabId":"t.1"}}]}]`)
	})
}
