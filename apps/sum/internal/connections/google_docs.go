package connections

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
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

// Google's Document reference lists these members of the StructuralElement
// and ParagraphElement unions as mutually exclusive: "At most one of the
// fields will be set in a response"
// (https://developers.google.com/workspace/docs/api/reference/rest/v1/documents#StructuralElement,
// #ParagraphElement). Tab's union has a single member, documentTab.
//
// A present member must be an object, and an element carrying two members is
// malformed. An element with none of them contributes no text: that is the {}
// the field mask leaves at the root for a section break or a non-text
// paragraph element, and Google's "at most one" allows it. A member that is
// not listed here, such as a kind Google adds later, is ignored the same way.
// The root field mask drops unlisted members before the response is sent, so
// rejecting them only where tables, tables of contents, and child tabs are
// selected whole would make the outcome depend on where the element sits.
// A tab without documentTab still fails, because skipping it would silently
// drop a whole tab.
var (
	googleStructuralElementKinds = []string{"paragraph", "sectionBreak", "table", "tableOfContents"}
	googleParagraphElementKinds  = []string{
		"textRun", "autoText", "pageBreak", "columnBreak", "footnoteReference", "horizontalRule",
		"equation", "inlineObjectElement", "person", "richLink", "dateElement", "dropdown",
	}
)

// normalizeGoogleDocument turns a documents.get response into the typed
// output. It fails closed when the response does not describe the requested
// document, carries no tabs, or has a malformed container anywhere on the
// path to a text run, rather than returning text that silently omits part of
// the document. A well-formed document without text runs yields empty text.
// Secrets are redacted from the joined text as well as from each field,
// because adjacent text runs can reassemble a secret no single run carried.
func normalizeGoogleDocument(raw jsontext.Value, requestedID string, secrets ...string) (jsontext.Value, *ActionError) {
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, &ActionError{Kind: "failed", Message: "google docs response is not a document resource"}
	}
	document, ok := decoded.(map[string]any)
	if !ok {
		return nil, &ActionError{Kind: "failed", Message: "google docs response is not a document resource"}
	}
	documentID, idErr := googleDocsString(document, "documentId")
	title, titleErr := googleDocsString(document, "title")
	revisionID, revisionErr := googleDocsString(document, "revisionId")
	if idErr != nil || titleErr != nil || revisionErr != nil {
		return nil, &ActionError{Kind: "failed", Message: "google docs response is not a document resource"}
	}
	if documentID == "" || documentID != requestedID {
		return nil, &ActionError{Kind: "failed", Message: "google docs response does not describe the requested document"}
	}
	tabs, present, err := googleDocsArray(document, "tabs", "document")
	if err != nil {
		return nil, googleDocsMalformed(err)
	}
	if !present || len(tabs) == 0 {
		return nil, &ActionError{Kind: "failed", Message: "google docs response carries no tab content"}
	}
	var text strings.Builder
	for index, tab := range tabs {
		if err := writeGoogleTabText(&text, tab, fmt.Sprintf("tabs[%d]", index)); err != nil {
			return nil, googleDocsMalformed(err)
		}
	}
	output, err := json.Marshal(googleDocsReadOutput{
		DocumentID: documentID,
		Title:      redactString(title, secrets...),
		RevisionID: redactString(revisionID, secrets...),
		Text:       redactString(text.String(), secrets...),
	})
	if err != nil {
		return nil, &ActionError{Kind: "failed", Message: "google docs output could not be encoded"}
	}
	return jsontext.Value(output), nil
}

func googleDocsMalformed(err error) *ActionError {
	return &ActionError{Kind: "failed", Message: "google docs response is malformed: " + err.Error()}
}

// writeGoogleTabText validates one tab and appends its text, then its child
// tabs' text. documentTab is the only member of the tab's union, and the
// walk requires it: a tab without it is malformed or of a kind this read
// cannot extract, and skipping it would drop the whole tab. Its body has a
// content list: the Docs reference says the body "always begins with a
// section break", so a missing container is malformed, not empty. Child tabs
// are optional.
func writeGoogleTabText(text *strings.Builder, value any, path string) error {
	tab, err := googleDocsObject(value, path)
	if err != nil {
		return err
	}
	documentTab, _, err := googleDocsMember(tab, "documentTab", path, true)
	if err != nil {
		return err
	}
	body, _, err := googleDocsMember(documentTab, "body", path+".documentTab", true)
	if err != nil {
		return err
	}
	content, _, err := googleDocsArray(body, "content", path+".documentTab.body")
	if err != nil {
		return err
	}
	if content == nil {
		return fmt.Errorf("%s.documentTab.body.content is missing", path)
	}
	if err := writeGoogleElementsText(text, content, path+".documentTab.body.content"); err != nil {
		return err
	}
	children, _, err := googleDocsArray(tab, "childTabs", path)
	if err != nil {
		return err
	}
	for index, child := range children {
		if err := writeGoogleTabText(text, child, fmt.Sprintf("%s.childTabs[%d]", path, index)); err != nil {
			return err
		}
	}
	return nil
}

// writeGoogleElementsText validates a list of structural elements and appends
// their text runs in order. A section break, or an element with no listed
// kind, contributes nothing.
func writeGoogleElementsText(text *strings.Builder, elements []any, path string) error {
	for index, value := range elements {
		elementPath := fmt.Sprintf("%s[%d]", path, index)
		element, err := googleDocsObject(value, elementPath)
		if err != nil {
			return err
		}
		kind, member, err := googleDocsUnionMember(element, googleStructuralElementKinds, elementPath)
		if err != nil {
			return err
		}
		memberPath := elementPath + "." + kind
		switch kind {
		case "paragraph":
			err = writeGoogleParagraphText(text, member, memberPath)
		case "table":
			err = writeGoogleTableText(text, member, memberPath)
		case "tableOfContents":
			// The reference does not promise a table of contents has entries,
			// so an absent content list is an empty one.
			var entries []any
			entries, _, err = googleDocsArray(member, "content", memberPath)
			if err == nil {
				err = writeGoogleElementsText(text, entries, memberPath+".content")
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// writeGoogleParagraphText appends a paragraph's text runs. A paragraph is
// "terminated with a newline character", so it always has elements. Only a
// text run contributes text; a person, date, rich link, or other listed kind,
// or the {} the mask leaves for one, contributes nothing.
func writeGoogleParagraphText(text *strings.Builder, paragraph map[string]any, path string) error {
	elements, _, err := googleDocsArray(paragraph, "elements", path)
	if err != nil {
		return err
	}
	if elements == nil {
		return fmt.Errorf("%s.elements is missing", path)
	}
	for index, value := range elements {
		elementPath := fmt.Sprintf("%s.elements[%d]", path, index)
		element, err := googleDocsObject(value, elementPath)
		if err != nil {
			return err
		}
		kind, run, err := googleDocsUnionMember(element, googleParagraphElementKinds, elementPath)
		if err != nil {
			return err
		}
		if kind != "textRun" {
			continue
		}
		content, contentPresent := run["content"].(string)
		if !contentPresent {
			return fmt.Errorf("%s.textRun.content is missing or not a string", elementPath)
		}
		text.WriteString(content)
	}
	return nil
}

// writeGoogleTableText appends every cell's content in row order. Tables are
// requested whole; a table has rows of cells, and each cell holds content.
func writeGoogleTableText(text *strings.Builder, table map[string]any, path string) error {
	rows, _, err := googleDocsArray(table, "tableRows", path)
	if err != nil {
		return err
	}
	if rows == nil {
		return fmt.Errorf("%s.tableRows is missing", path)
	}
	for rowIndex, rowValue := range rows {
		rowPath := fmt.Sprintf("%s.tableRows[%d]", path, rowIndex)
		row, err := googleDocsObject(rowValue, rowPath)
		if err != nil {
			return err
		}
		cells, _, err := googleDocsArray(row, "tableCells", rowPath)
		if err != nil {
			return err
		}
		if cells == nil {
			return fmt.Errorf("%s.tableCells is missing", rowPath)
		}
		for cellIndex, cellValue := range cells {
			cellPath := fmt.Sprintf("%s.tableCells[%d]", rowPath, cellIndex)
			cell, err := googleDocsObject(cellValue, cellPath)
			if err != nil {
				return err
			}
			content, _, err := googleDocsArray(cell, "content", cellPath)
			if err != nil {
				return err
			}
			if content == nil {
				return fmt.Errorf("%s.content is missing", cellPath)
			}
			if err := writeGoogleElementsText(text, content, cellPath+".content"); err != nil {
				return err
			}
		}
	}
	return nil
}

// googleDocsString reads an optional string member; a member that is present
// must be a string.
func googleDocsString(object map[string]any, key string) (string, error) {
	value, present := object[key]
	if !present {
		return "", nil
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("%s is not a string", key)
	}
	return text, nil
}

func googleDocsObject(value any, path string) (map[string]any, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s is not an object", path)
	}
	return object, nil
}

// googleDocsMember reads an object member. A present member must be a
// non-null object; an absent one is an error only when required.
func googleDocsMember(object map[string]any, key, path string, required bool) (map[string]any, bool, error) {
	value, present := object[key]
	if !present {
		if required {
			return nil, false, fmt.Errorf("%s.%s is missing", path, key)
		}
		return nil, false, nil
	}
	member, err := googleDocsObject(value, path+"."+key)
	return member, err == nil, err
}

// googleDocsUnionMember returns the one member of a union that the object
// carries, or "" when it carries none. Every present member must be an
// object, and more than one present member is malformed.
func googleDocsUnionMember(object map[string]any, kinds []string, path string) (string, map[string]any, error) {
	var found string
	var member map[string]any
	for _, kind := range kinds {
		value, present, err := googleDocsMember(object, kind, path, false)
		if err != nil {
			return "", nil, err
		}
		if !present {
			continue
		}
		if found != "" {
			return "", nil, fmt.Errorf("%s carries both %s and %s", path, found, kind)
		}
		found, member = kind, value
	}
	return found, member, nil
}

// googleDocsArray reads an optional array member. A present member must be a
// non-null array; an empty array is returned as a non-nil slice, so callers
// can tell an empty list from an absent one.
func googleDocsArray(object map[string]any, key, path string) ([]any, bool, error) {
	value, present := object[key]
	if !present {
		return nil, false, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, false, fmt.Errorf("%s.%s is not an array", path, key)
	}
	if items == nil {
		items = []any{}
	}
	return items, true, nil
}
