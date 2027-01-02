// Package usermsg turns the technical errors Conduit's services return
// (HTTP statuses, Go network errors, Ollama and Qdrant response bodies) into
// a sentence that tells the user what went wrong and what to do about it.
// The raw error is still what is logged and stored; the UI shows the
// friendly text and keeps the raw one for its tooltip.
package usermsg

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/MichalOndrejka/conduit/internal/config"
)

// Service names the service an error came from, when the caller knows it.
type Service string

const (
	Unknown       Service = ""
	Embedding     Service = "embedding"
	VectorStore   Service = "vector store"
	Preprocessing Service = "preprocessing"
	Source        Service = "source"
)

// ForPhase maps a sync phase (fetch, preprocess, embed) to the service that
// runs in it. The embed phase also writes to Qdrant, so it is left Unknown
// and Explain tells the two apart from the error text.
func ForPhase(phase string) Service {
	switch phase {
	case "fetch":
		return Source
	case "preprocess":
		return Preprocessing
	}
	return Unknown
}

var (
	httpStatusRe = regexp.MustCompile(`HTTP (\d{3})`)
	// Go's *url.Error: `Post "http://host/path": dial tcp ...`
	requestURLRe   = regexp.MustCompile(`(?:Get|Post|Put|Patch|Delete|Head) "([^"]+)"`)
	fromURLRe      = regexp.MustCompile(`HTTP \d{3} from (\S+?):?(?:\s|$)`)
	modelMissingRe = regexp.MustCompile(`model [\\"']*([^\\"'\s]+)[\\"']* not found`)
	expectedDimRe  = regexp.MustCompile(`expected dim: (\d+), got (\d+)`)
)

// Explain returns a user-facing explanation of raw, an error message from
// service (Unknown when the caller can't tell). cfg, when not nil, is used to
// tell which service a network error came from by its URL. It returns ""
// when raw matches no known problem, so the caller shows raw as it is.
func Explain(raw string, service Service, cfg *config.AppConfig) string {
	if raw == "" {
		return ""
	}
	lower := strings.ToLower(raw)
	if service == Unknown {
		service = guessService(raw, lower, cfg)
	}
	name := serviceName(service)

	switch {
	case service != Source && containsAny(lower, "exceeds the context length", "context length", "maximum context",
		"too many tokens", "input is too long", "input length exceeds"):
		if service == Preprocessing {
			return "A document is longer than the preprocessing model's context window. " +
				"Use a model with a larger context, or turn preprocessing off for this source type in Settings."
		}
		return "The text sent to the embedding model is longer than the model accepts. " +
			"In Settings → Embedding, set Max input tokens to the model's limit (512 for nomic-embed-text-v2-moe), then sync again."

	case service == VectorStore && strings.Contains(lower, "larger than allowed"):
		return "Qdrant rejected a request as larger than it allows. Raise Qdrant's service.max_request_size_mb " +
			"(environment variable QDRANT__SERVICE__MAX_REQUEST_SIZE_MB; 32 by default), then sync again."

	case modelMissingRe.MatchString(raw):
		model := modelMissingRe.FindStringSubmatch(raw)[1]
		return fmt.Sprintf("The model %q isn't installed in Ollama. Run \"ollama pull %s\", or correct the model name in Settings.", model, model)

	case strings.Contains(lower, "vector dimension error"), expectedDimRe.MatchString(lower):
		msg := "The embedding model returns vectors of a different size than the collection was created with."
		if m := expectedDimRe.FindStringSubmatch(lower); m != nil {
			msg = fmt.Sprintf("The collection holds %s-dimension vectors but the embedding model returns %s.", m[1], m[2])
		}
		return msg + " Set Dimensions in Settings → Embedding to what Verify reports, then clean the source embeddings and sync again."

	case containsAny(lower, "x509", "certificate"):
		return fmt.Sprintf("The TLS certificate of %s isn't trusted. If the server uses an internal certificate authority, "+
			"add it to the trusted certificates of the machine or container running Conduit.", hostOr(raw, name))

	case containsAny(lower, "connection refused", "actively refused", "no such host", "no route to host",
		"server misbehaving", "network is unreachable", "connection reset"):
		if service == Source {
			return fmt.Sprintf("Can't connect to %s. Check the server URL and that this machine can reach it (network, VPN, proxy).", hostOr(raw, "the server"))
		}
		return fmt.Sprintf("Can't connect to %s at %s. Make sure it is running and that the URL in Settings is right.", name, hostOr(raw, "the configured URL"))

	case containsAny(lower, "deadline exceeded", "client.timeout", "timeout awaiting", "i/o timeout"):
		if service == Embedding || service == Preprocessing {
			return fmt.Sprintf("%s didn't answer in time. It may be busy or still loading the model. Try again in a moment.", capitalize(name))
		}
		return fmt.Sprintf("%s didn't answer in time. Try again in a moment; if it keeps happening, check that it is reachable and not overloaded.", capitalize(name))

	case containsAny(lower, "not valid json", "invalid character '<'"):
		return fmt.Sprintf("%s answered with something other than JSON, often a login page or a proxy. Check the URL and the credential.", capitalize(name))
	}

	if m := httpStatusRe.FindStringSubmatch(raw); m != nil {
		code, _ := strconv.Atoi(m[1])
		return explainStatus(code, service, name)
	}
	return ""
}

func explainStatus(code int, service Service, name string) string {
	switch {
	case code == 401:
		switch service {
		case Source:
			return "The server rejected the credential (HTTP 401). Check on the Credentials page that the token is correct and hasn't expired."
		case VectorStore:
			return "Qdrant rejected the API key (HTTP 401). Check the API key in Settings → Vector store."
		}
		return fmt.Sprintf("%s rejected the request as unauthorized (HTTP 401). Check its URL and key in Settings.", capitalize(name))
	case code == 403:
		if service == Source {
			return "The credential isn't allowed to read this (HTTP 403). Give the token read access to what the source syncs " +
				"(for example Code, Work Items or Build), or check that its account can open the project."
		}
		return fmt.Sprintf("%s refused the request (HTTP 403). Check its key and permissions.", capitalize(name))
	case code == 404:
		switch service {
		case Source:
			return "Not found (HTTP 404). Check the server URL and the organization, project and repository names, " +
				"and that the credential's account can see them."
		case Embedding, Preprocessing:
			return fmt.Sprintf("%s's endpoint wasn't found (HTTP 404). Check the Base URL in Settings; for Ollama it ends in /v1.", capitalize(name))
		}
		return fmt.Sprintf("%s returned not found (HTTP 404).", capitalize(name))
	case code == 429:
		return fmt.Sprintf("%s is rate-limiting requests (HTTP 429). Wait a few minutes and sync again.", capitalize(name))
	case code == 413:
		return fmt.Sprintf("The request was too large for %s (HTTP 413).", name)
	case code >= 500:
		return fmt.Sprintf("%s had an internal error (HTTP %d). Try again; if it keeps failing, check its logs.", capitalize(name), code)
	}
	return ""
}

// guessService tells which service an error came from by its text, or by
// the URL in it compared with the configured service URLs.
func guessService(raw, lower string, cfg *config.AppConfig) Service {
	switch {
	case strings.HasPrefix(lower, "embedding api"), strings.Contains(lower, "/embeddings"):
		return Embedding
	case strings.HasPrefix(lower, "qdrant "), strings.Contains(lower, "/collections"):
		return VectorStore
	case strings.Contains(lower, "/chat/completions"):
		return Preprocessing
	}
	if cfg == nil {
		return Unknown
	}
	host := hostOf(raw)
	if host == "" {
		return Unknown
	}
	cfg = cfg.Snapshot()
	for _, c := range []struct {
		url string
		svc Service
	}{
		{cfg.Qdrant.URL, VectorStore},
		{cfg.Embedding.BaseURL, Embedding},
		{cfg.Preprocessing.BaseURL, Preprocessing},
	} {
		if u, err := url.Parse(c.url); err == nil && u.Host != "" && strings.EqualFold(u.Host, host) {
			return c.svc
		}
	}
	return Unknown
}

func serviceName(s Service) string {
	switch s {
	case Embedding:
		return "the embedding service"
	case VectorStore:
		return "Qdrant"
	case Preprocessing:
		return "the preprocessing model"
	case Source:
		return "the source server"
	}
	return "the server"
}

// hostOf returns the scheme://host of the URL in raw, or "".
func hostOf(raw string) string {
	u := urlIn(raw)
	if u == nil {
		return ""
	}
	return u.Host
}

func hostOr(raw, fallback string) string {
	if u := urlIn(raw); u != nil {
		return u.Scheme + "://" + u.Host
	}
	return fallback
}

func urlIn(raw string) *url.URL {
	for _, re := range []*regexp.Regexp{requestURLRe, fromURLRe} {
		if m := re.FindStringSubmatch(raw); m != nil {
			if u, err := url.Parse(m[1]); err == nil && u.Host != "" {
				return u
			}
		}
	}
	return nil
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
