package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nerolabs/silt/adapters/httpregistry"
	"github.com/nerolabs/silt/adapters/linkbook"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/ports"
)

// Embedding a nil registry makes any per-root lookup during refresh fail the test.
type libraryListing struct {
	ports.Registry
	entries []ports.Entry
	err     error
}

func (l libraryListing) All(context.Context) ([]ports.Entry, error) { return l.entries, l.err }

func TestLibraryListingKnowledge(t *testing.T) {
	b, err := linkbook.Open(t.TempDir() + "/links.json")
	if err != nil {
		t.Fatal(err)
	}
	h := link.Handle{Root: ports.Hash{1}, Key: ports.Hash{2}}
	if _, err = b.Add(h.String(), "sample"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name              string
		reg               ports.Registry
		known, registered bool
	}{
		{"disconnected", nil, false, false},
		{"remote", libraryListing{err: httpregistry.ErrAllNotServed}, false, false},
		{"empty", libraryListing{}, true, false},
		{"listed", libraryListing{entries: []ports.Entry{{Root: h.Root, FileSize: 123}}}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := uiServer{links: b, reg: tc.reg, privacy: true, token: "test"}
			for _, operator := range []bool{false, true} {
				r := httptest.NewRequest("GET", "/api/library", nil)
				if operator {
					r.Header.Set("Authorization", "Bearer test")
				}
				w := httptest.NewRecorder()
				s.apiLibrary(w, r)
				var doc libraryDoc
				if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
					t.Fatal(err)
				}
				if !operator {
					if len(doc.Library) != 0 || !doc.LinksWithheld || doc.OpaqueToYou != 0 || strings.Contains(w.Body.String(), "sample") {
						t.Fatalf("a reader without the token learned about the library: %s", w.Body)
					}
					continue
				}
				if len(doc.Library) != 1 || doc.ListingKnown != tc.known || doc.Library[0].OnChain != tc.registered || doc.LinksWithheld == operator || (doc.Library[0].Link != "") != operator {
					t.Fatalf("unexpected library state for operator=%t", operator)
				}
			}
		})
	}
}

// A node that saves no links must say so, so its page can explain that instead of offering a form
// that always fails.
func TestLibraryPageKnowsWhetherLinksAreKept(t *testing.T) {
	b, err := linkbook.Open(t.TempDir() + "/links.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, links := range []*linkbook.Book{nil, b} {
		s := uiServer{links: links, privacy: true, token: "test"}
		w := httptest.NewRecorder()
		s.apiLibrary(w, httptest.NewRequest("GET", "/api/library", nil))
		var doc libraryDoc
		if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc.KeepsLinks != (links != nil) {
			t.Fatalf("keepsLinks = %t with library on = %t", doc.KeepsLinks, links != nil)
		}
	}
	w := httptest.NewRecorder()
	(&uiServer{}).apiLibraryAdd(w, httptest.NewRequest("POST", "/api/library/add", nil))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "-library") {
		t.Fatalf("add on a node without a library: %d %s", w.Code, w.Body)
	}
}
