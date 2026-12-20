// Package googletest holds a Google Docs documents.get response fixture for
// tests. The fixture follows the published Docs API v1 reference shape
// (https://developers.google.com/docs/api/reference/rest/v1/documents) with
// tab content included: a title, opaque revision ID, a first tab whose body
// mixes a section break, a table of contents, styled text runs, a person chip,
// and a table, plus a nested child tab. It was assembled from that reference,
// not recorded from a live Google account.
package googletest

import (
	_ "embed"
	"net/http"
	"strings"
)

// DocumentID is the document identifier the fixture describes.
const DocumentID = "doc-1"

// DocumentPath is the Docs API v1 path of the fixture document relative to the
// https://docs.googleapis.com service endpoint.
const DocumentPath = "/v1/documents/" + DocumentID

// DocumentTitle and DocumentRevisionID are the fixture's top-level metadata.
const (
	DocumentTitle      = "Weekly operations"
	DocumentRevisionID = "ALBJ4LsZ3pDq8wXrQb0vYkFhN2Tg5mUeC7oSaJdW1lI6"
)

// DocumentText is the text of every text run in the fixture, in tab and
// structural order: the first tab's title, table of contents, heading,
// paragraphs, and table cells, then the child tab. The person chip is not a
// text run and contributes nothing.
const DocumentText = "Weekly operations\nStatus\nStatus\nThe scheduled source reports deploys are green.\nOwner: \nService\nState\napi\nhealthy\n\nAppendix: on-call rotation unchanged.\n"

//go:embed document.json
var documentJSON []byte

// Document returns a fresh copy of the full documents.get response body.
func Document() []byte {
	return append([]byte(nil), documentJSON...)
}

// ServeDocument answers a Docs API documents.get request for the fixture
// document and reports whether the request was one. Other paths are left for
// the caller to handle.
func ServeDocument(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/v1/documents/") {
		return false
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	if r.URL.Path != DocumentPath {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Requested entity was not found.","status":"NOT_FOUND"}}`))
		return true
	}
	_, _ = w.Write(documentJSON)
	return true
}
