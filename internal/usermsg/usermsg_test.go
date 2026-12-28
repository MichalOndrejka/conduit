package usermsg

import (
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/config"
)

func TestExplain(t *testing.T) {
	cfg := &config.AppConfig{}
	cfg.Embedding.BaseURL = "http://localhost:11434/v1"
	cfg.Qdrant.URL = "http://qdrant.local:6333"
	cfg.Preprocessing.BaseURL = "http://llm.local:11434/v1"

	cases := []struct {
		name    string
		raw     string
		service Service
		cfg     *config.AppConfig
		want    []string // substrings of the result; nil means ""
	}{
		{"empty", "", Embedding, cfg, nil},
		{"unknown problem", "something odd", Embedding, cfg, nil},
		{"ollama context limit", `embedding API: HTTP 400: {"error":{"message":"the input length exceeds the context length"}}`,
			Unknown, cfg, []string{"Max input tokens", "512"}},
		{"openai context limit", "This model's maximum context length is 8191 tokens", Embedding, nil, []string{"Max input tokens"}},
		{"preprocessing context limit", "input is too long", Preprocessing, nil, []string{"preprocessing model's context window"}},
		{"context words in a source error stay unexplained", "context length 5", Source, nil, nil},
		{"model not pulled", `embedding API: HTTP 404: {"error":{"message":"model \"nomic-embed-text-v2-moe\" not found, try pulling it first"}}`,
			Unknown, cfg, []string{`ollama pull nomic-embed-text-v2-moe`}},
		{"dimension mismatch", `qdrant PUT /collections/c/points: HTTP 400: {"status":{"error":"Wrong input: Vector dimension error: expected dim: 768, got 1024"}}`,
			Unknown, cfg, []string{"768-dimension", "returns 1024", "Dimensions"}},
		{"dimension mismatch without numbers", "Vector dimension error", VectorStore, nil, []string{"different size"}},
		{"untrusted certificate", `Get "https://ado.corp/org/_apis/projects": tls: failed to verify certificate: x509: certificate signed by unknown authority`,
			Source, nil, []string{"https://ado.corp", "certificate authority"}},
		{"embedding unreachable", `Post "http://localhost:11434/v1/embeddings": dial tcp [::1]:11434: connectex: No connection could be made because the target machine actively refused it.`,
			Unknown, cfg, []string{"embedding service", "http://localhost:11434", "running"}},
		{"qdrant request too large", `qdrant PUT /collections/c/points: HTTP 400: {"status":{"error":"Payload error: JSON payload (40894464 bytes) is larger than allowed (limit: 33554432 bytes)."}}`,
			Unknown, nil, []string{"Qdrant", "max_request_size_mb"}},
		{"qdrant unreachable by host", `Get "http://qdrant.local:6333/": dial tcp: lookup qdrant.local: no such host`,
			Unknown, cfg, []string{"Qdrant", "http://qdrant.local:6333"}},
		{"preprocessing unreachable by host", `Post "http://llm.local:11434/v1/x": dial tcp: connection refused`,
			Unknown, cfg, []string{"preprocessing model"}},
		{"unknown host without config", `Post "http://other:1/x": dial tcp: connection refused`,
			Unknown, nil, []string{"the server at http://other:1"}},
		{"unknown host with config", `Post "http://other:1/x": dial tcp: connection refused`,
			Unknown, cfg, []string{"the server at http://other:1"}},
		{"no url at all", "dial tcp: connection refused", Embedding, cfg, []string{"the configured URL"}},
		{"source unreachable", `Get "https://dev.azure.com/org": dial tcp: lookup dev.azure.com: no such host`,
			Source, nil, []string{"https://dev.azure.com", "VPN"}},
		{"source unreachable without url", "connection reset by peer", Source, nil, []string{"the server"}},
		{"embedding timeout", "context deadline exceeded", Embedding, nil, []string{"loading the model"}},
		{"source timeout", "Client.Timeout exceeded while awaiting headers", Source, nil, []string{"The source server didn't answer", "overloaded"}},
		{"html instead of json", "response is not valid JSON: invalid character '<' looking for beginning of value", Source, nil, []string{"login page"}},
		{"source 401", "HTTP 401 from https://dev.azure.com/org/_apis/x: Unauthorized", Source, nil, []string{"Credentials page"}},
		{"qdrant 401", "qdrant GET /collections: HTTP 401: nope", Unknown, nil, []string{"Qdrant rejected the API key"}},
		{"embedding 401", "embedding API: HTTP 401: nope", Unknown, nil, []string{"The embedding service rejected"}},
		{"source 403", "HTTP 403 from https://x/y: forbidden", Source, nil, []string{"read access"}},
		{"embedding 403", "embedding API: HTTP 403: forbidden", Unknown, nil, []string{"refused the request"}},
		{"source 404", "HTTP 404 from https://x/y: missing", Source, nil, []string{"organization, project and repository"}},
		{"embedding 404", "embedding API: HTTP 404: page not found", Unknown, nil, []string{"ends in /v1"}},
		{"preprocessing 404", "HTTP 404 from http://llm/v1/chat/completions: missing", Unknown, nil, []string{"The preprocessing model's endpoint"}},
		{"qdrant 404", "qdrant GET /x: HTTP 404: missing", Unknown, nil, []string{"Qdrant returned not found"}},
		{"429", "HTTP 429 from https://x/y: slow down", Source, nil, []string{"rate-limiting"}},
		{"413", "embedding API: HTTP 413: big", Unknown, nil, []string{"too large"}},
		{"500", "embedding API: HTTP 502: bad gateway", Unknown, nil, []string{"internal error (HTTP 502)"}},
		{"other status", "HTTP 418 from https://x/y: teapot", Source, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Explain(c.raw, c.service, c.cfg)
			if c.want == nil {
				if got != "" {
					t.Fatalf("Explain = %q, want \"\"", got)
				}
				return
			}
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("Explain = %q, want it to contain %q", got, w)
				}
			}
		})
	}
}

func TestForPhase(t *testing.T) {
	for phase, want := range map[string]Service{"fetch": Source, "preprocess": Preprocessing, "embed": Unknown, "": Unknown} {
		if got := ForPhase(phase); got != want {
			t.Errorf("ForPhase(%q) = %q, want %q", phase, got, want)
		}
	}
}

func TestHelpers(t *testing.T) {
	if capitalize("") != "" {
		t.Error("capitalize of empty")
	}
	if got := hostOr(`Get "::bad": x`, "fb"); got != "fb" {
		t.Errorf("hostOr with an unparsable URL = %q", got)
	}
}
