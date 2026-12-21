// Package googletest holds a Google Docs documents.get response fixture for
// tests. The fixture follows the published Docs API v1 reference shape
// (https://developers.google.com/docs/api/reference/rest/v1/documents) with
// tab content included: a title, opaque revision ID, a first tab whose body
// mixes a section break, a table of contents, styled text runs, a person chip,
// and a table, plus a nested child tab. It was assembled from that reference,
// not recorded from a live Google account. ServeDocument projects it by the
// request's field mask, as documents.get does.
package googletest

import (
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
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

// document returns a fresh copy of the full documents.get response body.
func document() []byte {
	return append([]byte(nil), documentJSON...)
}

// ServeDocument answers a Docs API documents.get request for the fixture
// document and reports whether the request was one. The response is the
// fixture projected by the request's fields parameter; an invalid mask gets
// 400 INVALID_ARGUMENT. Other paths are left for the caller to handle.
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
	body, err := ProjectDocument(r.URL.Query().Get("fields"))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Invalid field selection.","status":"INVALID_ARGUMENT"}}`))
		return true
	}
	_, _ = w.Write(body)
	return true
}

// ProjectDocument returns the fixture document filtered by a documents.get
// field mask, following Google's field-mask guide
// (https://developers.google.com/workspace/docs/api/how-tos/field-masks):
// comma-separated fields, dot-separated subfields, parenthesized subfields of
// one type, and * or an empty mask for every field. A selected field keeps
// all its descendants. A selection applies to each element of a list, and a
// list element with no selected field stays as {}, as the guide's example
// shows for a masked section break. Unselected fields are omitted.
func ProjectDocument(mask string) ([]byte, error) {
	selected, err := parseFieldMask(mask)
	if err != nil {
		return nil, err
	}
	if selected.whole {
		return document(), nil
	}
	var document any
	if err := json.Unmarshal(documentJSON, &document); err != nil {
		return nil, err
	}
	projected, err := project(document, selected)
	if err != nil {
		return nil, err
	}
	return json.Marshal(projected, json.Deterministic(true))
}

// fieldSelection is a parsed field mask: either the whole value or a set of
// selected fields, each with its own selection.
type fieldSelection struct {
	whole  bool
	fields map[string]*fieldSelection
}

func (s *fieldSelection) child(name string) *fieldSelection {
	if s.fields == nil {
		s.fields = map[string]*fieldSelection{}
	}
	if s.fields[name] == nil {
		s.fields[name] = &fieldSelection{}
	}
	return s.fields[name]
}

func (s *fieldSelection) merge(other *fieldSelection) {
	s.whole = s.whole || other.whole
	for name, selection := range other.fields {
		s.child(name).merge(selection)
	}
}

func parseFieldMask(mask string) (*fieldSelection, error) {
	if trimmed := strings.TrimSpace(mask); trimmed == "" || trimmed == "*" {
		return &fieldSelection{whole: true}, nil
	}
	parser := &fieldMaskParser{mask: mask}
	selection, err := parser.list()
	if err != nil {
		return nil, err
	}
	if parser.skipSpace(); parser.position != len(mask) {
		return nil, fmt.Errorf("field mask %q has unexpected %q at %d", mask, mask[parser.position], parser.position)
	}
	return selection, nil
}

type fieldMaskParser struct {
	mask     string
	position int
}

func (p *fieldMaskParser) skipSpace() {
	for p.position < len(p.mask) && p.mask[p.position] == ' ' {
		p.position++
	}
}

func (p *fieldMaskParser) peek() byte {
	p.skipSpace()
	if p.position == len(p.mask) {
		return 0
	}
	return p.mask[p.position]
}

// list parses item (',' item)*, where item is a dotted path optionally
// followed by a parenthesized list of subfields.
func (p *fieldMaskParser) list() (*fieldSelection, error) {
	selection := &fieldSelection{}
	for {
		node := selection
		for {
			name, err := p.name()
			if err != nil {
				return nil, err
			}
			node = node.child(name)
			if p.peek() != '.' {
				break
			}
			p.position++
		}
		if p.peek() == '(' {
			p.position++
			sub, err := p.list()
			if err != nil {
				return nil, err
			}
			if p.peek() != ')' {
				return nil, fmt.Errorf("field mask %q has an unclosed parenthesis", p.mask)
			}
			p.position++
			node.merge(sub)
		} else {
			node.whole = true
		}
		if p.peek() != ',' {
			return selection, nil
		}
		p.position++
	}
}

func (p *fieldMaskParser) name() (string, error) {
	p.skipSpace()
	start := p.position
	for p.position < len(p.mask) {
		c := p.mask[p.position]
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			break
		}
		p.position++
	}
	if p.position == start {
		return "", fmt.Errorf("field mask %q has an empty field name at %d", p.mask, start)
	}
	return p.mask[start:p.position], nil
}

func project(value any, selection *fieldSelection) (any, error) {
	if selection.whole {
		return value, nil
	}
	switch typed := value.(type) {
	case map[string]any:
		projected := map[string]any{}
		for name, child := range selection.fields {
			if field, present := typed[name]; present {
				value, err := project(field, child)
				if err != nil {
					return nil, fmt.Errorf("%s.%w", name, err)
				}
				projected[name] = value
			}
		}
		return projected, nil
	case []any:
		projected := make([]any, len(typed))
		for index, element := range typed {
			value, err := project(element, selection)
			if err != nil {
				return nil, err
			}
			projected[index] = value
		}
		return projected, nil
	default:
		return nil, errors.New("selects subfields of a field that has none")
	}
}
