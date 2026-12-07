package rag

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/config"
)

func embeddingAt(url, model string) *EmbeddingService {
	cfg := &config.AppConfig{}
	cfg.Embedding.BaseURL = url
	cfg.Embedding.Model = model
	cfg.Embedding.MaxInputTokens = 100
	return NewEmbeddingService(cfg)
}

func TestEmbedFailsOnBadResponses(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"http error": func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", http.StatusTooManyRequests) },
		"not json":   func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"no data":    func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"data":[]}`)) },
		"short body": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "50")
			_, _ = w.Write([]byte("{"))
		},
	}
	for name, h := range cases {
		srv := httptest.NewServer(h)
		if _, err := embeddingAt(srv.URL, "m").Embed(context.Background(), "hi"); err == nil {
			t.Errorf("%s: want an error", name)
		}
		srv.Close()
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	if _, err := embeddingAt(closed.URL, "m").Embed(context.Background(), "hi"); err == nil {
		t.Error("unreachable server: want an error")
	}
	if _, err := embeddingAt("http://bad host", "m").Embed(context.Background(), "hi"); err == nil {
		t.Error("bad URL: want an error")
	}
}

func TestEmbedBacksOffAMultiByteRuneAtTheLimit(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = body.Input
		_, _ = w.Write([]byte(`{"data":[{"embedding":[1]}]}`))
	}))
	defer srv.Close()
	svc := embeddingAt(srv.URL, "m")
	maxChars := svc.cfg.Embedding.MaxInputTokens * charsPerToken
	// The 2-byte rune straddles the limit: byte maxChars is its continuation.
	text := strings.Repeat("a", maxChars-1) + "é" + "tail"
	if _, err := svc.Embed(context.Background(), text); err != nil {
		t.Fatal(err)
	}
	if got != strings.Repeat("a", maxChars-1) {
		t.Errorf("sent %d bytes %q", len(got), got)
	}
}

func TestModelDigestReadsOllamaTags(t *testing.T) {
	tags := `{"models":[{"name":"other:1","digest":"x"},{"name":"nomic:latest","model":"nomic:latest","digest":"d-nomic"},{"name":"bge:v2","model":"bge:v2","digest":"d-bge"}]}`
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = w.Write([]byte(tags))
	}))
	defer srv.Close()
	ctx := context.Background()
	for model, want := range map[string]string{"nomic": "d-nomic", "nomic:latest": "d-nomic", "bge:v2": "d-bge", "unlisted": ""} {
		got, err := embeddingAt(srv.URL+"/v1/", model).ModelDigest(ctx)
		if err != nil || got != want {
			t.Errorf("%s: digest %q, err %v, want %q", model, got, err, want)
		}
		if path != "/api/tags" {
			t.Errorf("asked %s, want /api/tags beside /v1", path)
		}
	}
}

func TestModelDigestDistinguishesMissingEndpointFromFailure(t *testing.T) {
	serve := func(h http.HandlerFunc) *httptest.Server { return httptest.NewServer(h) }

	notOllama := serve(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	defer notOllama.Close()
	if d, err := embeddingAt(notOllama.URL, "m").ModelDigest(context.Background()); d != "" || err != nil {
		t.Errorf("404: %q, %v", d, err)
	}
	garbage := serve(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("nope")) })
	defer garbage.Close()
	if d, err := embeddingAt(garbage.URL, "m").ModelDigest(context.Background()); d != "" || err != nil {
		t.Errorf("garbage: %q, %v", d, err)
	}
	failing := serve(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", http.StatusBadGateway) })
	defer failing.Close()
	if _, err := embeddingAt(failing.URL, "m").ModelDigest(context.Background()); err == nil {
		t.Error("5xx: want an error, not a guessed empty digest")
	}
	short := serve(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "50")
		_, _ = w.Write([]byte("{"))
	})
	defer short.Close()
	if _, err := embeddingAt(short.URL, "m").ModelDigest(context.Background()); err == nil {
		t.Error("truncated body: want an error")
	}
	closed := serve(func(w http.ResponseWriter, r *http.Request) {})
	closed.Close()
	if _, err := embeddingAt(closed.URL, "m").ModelDigest(context.Background()); err == nil {
		t.Error("unreachable: want an error")
	}
	if _, err := embeddingAt("http://bad host", "m").ModelDigest(context.Background()); err == nil {
		t.Error("bad URL: want an error")
	}
}

func TestPrepareFingerprintTracksModelDigestAndFailsEarly(t *testing.T) {
	digest := "d1"
	tagsStatus := http.StatusOK
	embedStatus := http.StatusOK
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			if tagsStatus != http.StatusOK {
				http.Error(w, "x", tagsStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"models": []map[string]string{{"name": "m:latest", "digest": digest}}})
			return
		}
		if embedStatus != http.StatusOK {
			http.Error(w, "x", embedStatus)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"embedding":[1,2,3]}]}`))
	}))
	defer embedSrv.Close()

	qdStatus := http.StatusOK
	qd := &minimalQdrant{}
	qdH := qd.handler()
	qdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if qdStatus != http.StatusOK {
			http.Error(w, "x", qdStatus)
			return
		}
		qdH(w, r)
	}))
	defer qdSrv.Close()

	cfg := &config.AppConfig{}
	cfg.Qdrant.URL = qdSrv.URL
	cfg.Embedding.BaseURL = embedSrv.URL + "/v1"
	cfg.Embedding.Model = "m"
	cfg.Embedding.MaxInputTokens = 100
	cfg.Chunking.MaxChunkSize = 100
	cfg.Chunking.Overlap = 10
	d := NewDocumentIndexer(NewVectorStore(cfg), NewEmbeddingService(cfg), NewTextChunker(cfg))
	ctx := context.Background()

	fp1, err := d.Prepare(ctx, "c_prep", "p")
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := d.Prepare(ctx, "c_prep", "p"); again != fp1 {
		t.Error("fingerprint is not stable")
	}
	if other, _ := d.Prepare(ctx, "c_prep", "q"); other == fp1 {
		t.Error("preprocessing fingerprint not part of it")
	}
	digest = "d2"
	if other, _ := d.Prepare(ctx, "c_prep", "p"); other == fp1 {
		t.Error("a re-pulled model with new weights must change the fingerprint")
	}
	tagsStatus = http.StatusNotFound // no digest: the endpoint stands in for it
	if noDigest, err := d.Prepare(ctx, "c_prep", "p"); err != nil || noDigest == fp1 {
		t.Errorf("no digest: %q, %v", noDigest, err)
	}
	tagsStatus = http.StatusInternalServerError
	if _, err := d.Prepare(ctx, "c_prep", "p"); err == nil {
		t.Error("digest read failure must fail the prepare")
	}
	tagsStatus, qdStatus = http.StatusOK, http.StatusInternalServerError
	if _, err := d.Prepare(ctx, "c_prep", "p"); err == nil {
		t.Error("collection failure must fail the prepare")
	}
	embedStatus = http.StatusInternalServerError
	if _, err := d.Prepare(ctx, "c_prep", "p"); err == nil || !strings.Contains(err.Error(), "embedding API") {
		t.Errorf("probe failure: %v", err)
	}
}
