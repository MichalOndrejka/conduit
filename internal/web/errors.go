package web

import (
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/usermsg"
)

// friendlyError returns what the UI shows for raw, an error from service:
// the user-facing explanation when usermsg knows the problem, else raw.
func (s *Server) friendlyError(raw string, service usermsg.Service) string {
	if msg := usermsg.Explain(raw, service, s.cfg); msg != "" {
		return msg
	}
	return raw
}

func (s *Server) syncErrorHint(syncErr, phase *string) string {
	return syncErrorHint(s.cfg, syncErr, phase)
}

// syncErrorHint explains a source's stored sync error, or "" when it has
// none or the error isn't a known problem.
func syncErrorHint(cfg *config.AppConfig, syncErr, phase *string) string {
	if syncErr == nil {
		return ""
	}
	p := ""
	if phase != nil {
		p = *phase
	}
	return usermsg.Explain(*syncErr, usermsg.ForPhase(p), cfg)
}

// writeJSONError answers a JSON endpoint with {ok:false} and the friendly
// error, keeping the raw one as "detail" for the page's tooltip.
func (s *Server) writeJSONError(w http.ResponseWriter, err error, service usermsg.Service) {
	log.Printf("warning: %v", err)
	writeJSON(w, map[string]any{"ok": false, "error": s.friendlyError(err.Error(), service), "detail": err.Error()})
}

// errorPage answers a failed page action with a page that says what (a whole
// sentence, "The source could not be deleted.") went wrong and why. service
// is where the error comes from when it isn't Conduit's own files. Endpoints
// that scripts call use httpError instead.
func (s *Server) errorPage(w http.ResponseWriter, err error, what string, service usermsg.Service) {
	log.Printf("error: %s %v", what, err)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusInternalServerError)
	s.render(w, s.errorTmpl, "base", map[string]any{
		"Active": "",
		"What":   what,
		"Why":    s.explainFailure(err, service),
		"Detail": err.Error(),
	})
}

// explainFailure says why a page action failed, without the raw error.
func (s *Server) explainFailure(err error, service usermsg.Service) string {
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	if errors.As(err, &pathErr) || errors.As(err, &linkErr) {
		return "Conduit couldn't read or write a file in its data folder. Check that the disk isn't full and that Conduit is allowed to write there, then try again."
	}
	if msg := usermsg.Explain(err.Error(), service, s.cfg); msg != "" {
		return msg
	}
	return "Something unexpected went wrong. Try again; if it keeps failing, the details are in Conduit's log."
}
