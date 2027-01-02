package sources

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/models"
)

// Skipping TLS verification must not also skip the corporate proxy. The
// environment is read once per process, so this checks which function picks
// the proxy instead of setting HTTPS_PROXY.
func TestUnverifiedTLSKeepsTheProxy(t *testing.T) {
	a := &APISource{src: &models.SourceDefinition{Config: map[string]string{"VerifySSL": "false"}}}
	tr := a.transport()
	if tr == nil || !tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("VerifySSL=false must skip TLS verification")
	}
	if tr.Proxy == nil || reflect.ValueOf(tr.Proxy).Pointer() != reflect.ValueOf(http.ProxyFromEnvironment).Pointer() {
		t.Error("the proxy from the environment is ignored")
	}
	if verified := (&APISource{src: &models.SourceDefinition{Config: map[string]string{}}}).transport(); verified != nil {
		t.Error("a verified source must use the default transport")
	}
}
