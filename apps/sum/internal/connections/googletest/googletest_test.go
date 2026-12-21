package googletest

import (
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"
)

// readMask is the field mask google.docs.read sends, stated here
// independently so the projection is checked against the real request.
const readMask = "documentId,title,revisionId,tabs(childTabs,documentTab.body.content(paragraph.elements.textRun.content,table,tableOfContents))"

func decode(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		t.Fatal(err)
	}
	return object
}

func walk(value any, visit func(key string, value any)) {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			visit(key, child)
			walk(child, visit)
		}
	case []any:
		for _, child := range typed {
			walk(child, visit)
		}
	}
}

// With includeTabsContent=true the Docs reference says "all internal links
// will be exposed as link.bookmark and link.heading", each a HeadingLink or
// BookmarkLink carrying id and tabId; the legacy headingId and bookmarkId are
// no longer used.
func TestDocumentInternalLinksUseTabAwareReferences(t *testing.T) {
	links := 0
	walk(decode(t, document()), func(key string, value any) {
		if key != "link" {
			return
		}
		links++
		link, _ := value.(map[string]any)
		for _, legacy := range []string{"headingId", "bookmarkId"} {
			if _, present := link[legacy]; present {
				t.Errorf("link uses legacy %s with tab content included: %v", legacy, link)
			}
		}
		for _, kind := range []string{"heading", "bookmark"} {
			if target, present := link[kind].(map[string]any); present {
				if id, _ := target["id"].(string); id == "" {
					t.Errorf("link.%s has no id: %v", kind, link)
				}
				if tabID, _ := target["tabId"].(string); tabID == "" {
					t.Errorf("link.%s has no tabId: %v", kind, link)
				}
			}
		}
	})
	if links == 0 {
		t.Fatal("fixture has no internal link to check")
	}
}

func TestProjectDocumentByReadMask(t *testing.T) {
	projected, err := ProjectDocument(readMask)
	if err != nil {
		t.Fatal(err)
	}
	full := decode(t, document())
	root := decode(t, projected)
	if keys := sortedKeys(root); !reflect.DeepEqual(keys, []string{"documentId", "revisionId", "tabs", "title"}) {
		t.Fatalf("projected root keys %v", keys)
	}
	tab := root["tabs"].([]any)[0].(map[string]any)
	if keys := sortedKeys(tab); !reflect.DeepEqual(keys, []string{"childTabs", "documentTab"}) {
		t.Fatalf("projected root tab keys %v", keys)
	}
	documentTab := tab["documentTab"].(map[string]any)
	if keys := sortedKeys(documentTab); !reflect.DeepEqual(keys, []string{"body"}) {
		t.Fatalf("projected documentTab keys %v", keys)
	}
	content := documentTab["body"].(map[string]any)["content"].([]any)
	if section := content[0].(map[string]any); len(section) != 0 {
		t.Fatalf("masked section break element %v, want {}", section)
	}
	fullTab := full["tabs"].([]any)[0].(map[string]any)
	fullContent := fullTab["documentTab"].(map[string]any)["body"].(map[string]any)["content"].([]any)
	if len(content) != len(fullContent) {
		t.Fatalf("projection kept %d of %d structural elements", len(content), len(fullContent))
	}
	for index, element := range fullContent {
		object := element.(map[string]any)
		for _, whole := range []string{"table", "tableOfContents"} {
			if value, present := object[whole]; present && !reflect.DeepEqual(content[index].(map[string]any)[whole], value) {
				t.Fatalf("selected %s at %d was not kept whole", whole, index)
			}
		}
		if paragraph, present := object["paragraph"].(map[string]any); present {
			projectedParagraph := content[index].(map[string]any)["paragraph"].(map[string]any)
			if keys := sortedKeys(projectedParagraph); !reflect.DeepEqual(keys, []string{"elements"}) {
				t.Fatalf("projected paragraph keys %v", keys)
			}
			for elementIndex, item := range paragraph["elements"].([]any) {
				projectedItem := projectedParagraph["elements"].([]any)[elementIndex].(map[string]any)
				run, isRun := item.(map[string]any)["textRun"].(map[string]any)
				want := map[string]any{}
				if isRun {
					want = map[string]any{"textRun": map[string]any{"content": run["content"]}}
				}
				if !reflect.DeepEqual(projectedItem, want) {
					t.Fatalf("projected paragraph element %v, want %v", projectedItem, want)
				}
			}
		}
	}
	if !reflect.DeepEqual(tab["childTabs"], fullTab["childTabs"]) {
		t.Fatal("selected childTabs were not kept whole")
	}
	if len(projected) >= len(document()) {
		t.Fatalf("projection is %d bytes, not smaller than the %d-byte document", len(projected), len(document()))
	}
}

func TestProjectDocumentSyntax(t *testing.T) {
	for _, mask := range []string{"", "*"} {
		projected, err := ProjectDocument(mask)
		if err != nil || !reflect.DeepEqual(decode(t, projected), decode(t, document())) {
			t.Fatalf("mask %q did not select the whole document: %v", mask, err)
		}
	}
	projected, err := ProjectDocument("title , tabs.tabProperties(tabId),tabs.tabProperties.title")
	if err != nil {
		t.Fatal(err)
	}
	want := `{"title":"Weekly operations","tabs":[{"tabProperties":{"tabId":"t.0","title":"Tab 1"}}]}`
	if !reflect.DeepEqual(decode(t, projected), decode(t, []byte(want))) {
		t.Fatalf("merged projection %s, want %s", projected, want)
	}
	for _, invalid := range []string{"title,", ",title", "tabs(", "tabs)", "tabs()", "tabs..documentTab", "tabs(documentTab))", "title.content", "ti tle"} {
		if _, err := ProjectDocument(invalid); err == nil {
			t.Fatalf("mask %q was accepted", invalid)
		}
	}
}

func TestServeDocumentProjectsRequestedFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ServeDocument(w, r) {
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	get := func(fields string) (int, []byte) {
		t.Helper()
		response, err := server.Client().Get(server.URL + DocumentPath + "?" + url.Values{"fields": {fields}}.Encode())
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, body
	}
	status, body := get(readMask)
	want, err := ProjectDocument(readMask)
	if err != nil || status != http.StatusOK || string(body) != string(want) {
		t.Fatalf("served status %d, projection error %v", status, err)
	}
	if status, _ = get("tabs("); status != http.StatusBadRequest {
		t.Fatalf("invalid mask served status %d, want 400", status)
	}
}

func sortedKeys(object map[string]any) []string {
	return slices.Sorted(maps.Keys(object))
}
