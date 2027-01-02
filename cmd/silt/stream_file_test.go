package main

import (
	"bytes"
	"context"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/core/crypto"
	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/core/registry"
	"github.com/nerolabs/silt/ports"
)

// TestADownloadArrivesWindowByWindow: the whole file, and a range wider than a window, come back
// exact with their full length promised. When a later window can't be had, the reader gets a broken
// transfer and not a short file that looks complete; when the first can't, an error response.
func TestADownloadArrivesWindowByWindow(t *testing.T) {
	s, _ := fundServer(t, 0)
	reg := registry.New()
	s.reg = reg
	data := make([]byte, 2*streamWindow+12345)
	rand.New(rand.NewSource(5)).Read(data)
	h, err := pipeline.Add(context.Background(), s.nd.Store(), reg, bytes.NewReader(data),
		pipeline.Options{ChunkSize: pipeline.DefaultChunkSize, Mode: crypto.Convergent})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(s.apiFetch))
	defer srv.Close()
	get := func(rng string) (*http.Response, []byte, error) {
		r, _ := http.NewRequest("GET", srv.URL+"/api/fetch?link="+url.QueryEscape(h.String()), nil)
		if rng != "" {
			r.Header.Set("Range", rng)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp, b, err
	}
	resp, b, err := get("")
	if err != nil || resp.StatusCode != 200 || resp.ContentLength != int64(len(data)) || !bytes.Equal(b, data) {
		t.Fatalf("whole file: status %d, length %d, %d bytes, err %v", resp.StatusCode, resp.ContentLength, len(b), err)
	}
	resp, b, err = get("bytes=100-")
	if err != nil || resp.StatusCode != 206 || !bytes.Equal(b, data[100:]) {
		t.Fatalf("open range: status %d, %d bytes, err %v", resp.StatusCode, len(b), err)
	}

	m, err := pipeline.OpenManifest(context.Background(), s.nd.Store(), reg, h)
	if err != nil {
		t.Fatal(err)
	}
	st := s.nd.Store().(*memstore.Store)
	ids := m.ChunkIDs()
	// The last stripe holds the end of the file, in the last window: lose more of it than it can.
	for _, id := range append(append([]ports.ChunkID{}, ids[len(ids)-4:]...), m.ParityIDs()[len(m.ParityIDs())-(m.N-m.K):]...) {
		st.Delete(context.Background(), id)
	}
	if resp, b, err = get(""); err == nil || resp.StatusCode != 200 || len(b) >= len(data) {
		t.Fatalf("a lost later window: status %d, %d bytes, err %v; want a broken transfer", resp.StatusCode, len(b), err)
	}
	for _, id := range append(append([]ports.ChunkID{}, ids[:m.K]...), m.ParityIDs()[:m.N-m.K]...) {
		st.Delete(context.Background(), id)
	}
	if resp, _, _ = get(""); resp.StatusCode < 500 {
		t.Fatalf("a lost first window: status %d, want an error response", resp.StatusCode)
	}
}
