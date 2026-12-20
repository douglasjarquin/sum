package connections

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/url"
	"strings"
)

// Google publishes Drive and the OAuth userinfo identity endpoint on its API
// root https://www.googleapis.com, but the Docs API only on its own service
// endpoint https://docs.googleapis.com
// (https://developers.google.com/docs/api/reference/rest).
const (
	googleAPIRootHost   = "www.googleapis.com"
	googleDocsServerURL = "https://docs.googleapis.com"
)

// googleDocsReadFields is the documents.get field mask for google.docs.read.
// It asks only for the metadata and text runs the normalized output uses.
// Table and table-of-contents elements and child tabs are requested whole
// because a field mask cannot follow their recursive structure.
const googleDocsReadFields = "documentId,title,revisionId,tabs(childTabs,documentTab.body.content(paragraph.elements.textRun.content,table,tableOfContents))"

// googleDocsBaseURL returns the server a Google connection reads documents
// from. A connection on Google's API root uses the published Docs service
// endpoint; any other server URL, such as a loopback provider fixture, serves
// the Docs paths itself.
func googleDocsBaseURL(serverURL string) string {
	parsed, err := url.Parse(serverURL)
	if err != nil || parsed.Scheme != "https" || !strings.EqualFold(parsed.Hostname(), googleAPIRootHost) {
		return serverURL
	}
	return googleDocsServerURL
}

// googleDocsReadQuery selects every tab's content, the document as it reads
// with pending suggestions rejected, and the field mask above.
func googleDocsReadQuery() url.Values {
	query := url.Values{}
	query.Set("includeTabsContent", "true")
	query.Set("suggestionsViewMode", "PREVIEW_WITHOUT_SUGGESTIONS")
	query.Set("fields", googleDocsReadFields)
	return query
}

// googleDocsReadOutput is the bounded typed output of google.docs.read.
// Text is the content of every text run in the document, in tab order
// (each tab followed by its child tabs) and structural order within a tab,
// including table cells and tables of contents. Elements that are not text
// runs, such as people, dates, rich links, and inline objects, contribute no
// text. RevisionID is empty when Google omits it, which the Docs reference
// says happens when the user lacks edit access.
type googleDocsReadOutput struct {
	DocumentID string `json:"document_id"`
	Title      string `json:"title"`
	RevisionID string `json:"revision_id"`
	Text       string `json:"text"`
}

type googleDocument struct {
	DocumentID string      `json:"documentId"`
	Title      string      `json:"title"`
	RevisionID string      `json:"revisionId"`
	Tabs       []googleTab `json:"tabs"`
}

type googleTab struct {
	ChildTabs   []googleTab `json:"childTabs"`
	DocumentTab *struct {
		Body struct {
			Content []googleStructuralElement `json:"content"`
		} `json:"body"`
	} `json:"documentTab"`
}

type googleStructuralElement struct {
	Paragraph *struct {
		Elements []struct {
			TextRun *struct {
				Content string `json:"content"`
			} `json:"textRun"`
		} `json:"elements"`
	} `json:"paragraph"`
	Table *struct {
		TableRows []struct {
			TableCells []struct {
				Content []googleStructuralElement `json:"content"`
			} `json:"tableCells"`
		} `json:"tableRows"`
	} `json:"table"`
	TableOfContents *struct {
		Content []googleStructuralElement `json:"content"`
	} `json:"tableOfContents"`
}

// normalizeGoogleDocument turns a documents.get response into the typed
// output. It fails closed when the response does not describe the requested
// document or carries no tab content, rather than returning an empty brief.
// Secrets are redacted from the joined text as well as from each field,
// because adjacent text runs can reassemble a secret no single run carried.
func normalizeGoogleDocument(raw jsontext.Value, requestedID string, secrets ...string) (jsontext.Value, *ActionError) {
	var document googleDocument
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, &ActionError{Kind: "failed", Message: "google docs response is not a document resource"}
	}
	if document.DocumentID == "" || document.DocumentID != requestedID {
		return nil, &ActionError{Kind: "failed", Message: "google docs response does not describe the requested document"}
	}
	if len(document.Tabs) == 0 {
		return nil, &ActionError{Kind: "failed", Message: "google docs response carries no tab content"}
	}
	var text strings.Builder
	for _, tab := range document.Tabs {
		writeGoogleTabText(&text, tab)
	}
	output, err := json.Marshal(googleDocsReadOutput{
		DocumentID: document.DocumentID,
		Title:      redactString(document.Title, secrets...),
		RevisionID: redactString(document.RevisionID, secrets...),
		Text:       redactString(text.String(), secrets...),
	})
	if err != nil {
		return nil, &ActionError{Kind: "failed", Message: "google docs output could not be encoded"}
	}
	return jsontext.Value(output), nil
}

func writeGoogleTabText(text *strings.Builder, tab googleTab) {
	if tab.DocumentTab != nil {
		writeGoogleElementsText(text, tab.DocumentTab.Body.Content)
	}
	for _, child := range tab.ChildTabs {
		writeGoogleTabText(text, child)
	}
}

func writeGoogleElementsText(text *strings.Builder, elements []googleStructuralElement) {
	for _, element := range elements {
		switch {
		case element.Paragraph != nil:
			for _, item := range element.Paragraph.Elements {
				if item.TextRun != nil {
					text.WriteString(item.TextRun.Content)
				}
			}
		case element.Table != nil:
			for _, row := range element.Table.TableRows {
				for _, cell := range row.TableCells {
					writeGoogleElementsText(text, cell.Content)
				}
			}
		case element.TableOfContents != nil:
			writeGoogleElementsText(text, element.TableOfContents.Content)
		}
	}
}
