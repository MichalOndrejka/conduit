package web

import (
	"log"
	"net/http"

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
