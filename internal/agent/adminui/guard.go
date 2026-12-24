package adminui

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/hostguard"
)

// guard stands in front of the whole listener, before pairing too: the admin
// page, /mcp, the app proxy and the provisioning relay. A web page the person
// visits must not reach them, neither through a name it points at this
// computer nor with a blind POST.
//
// A request that carries the host's token passes under any name. A page
// cannot know the token, and remote command lines, MCP clients and the
// console in front of this page (local, on a phone, through the relay) send
// it. It counts only in the Authorization header.
func (s *Server) guard(next http.Handler) http.Handler {
	var o hostguard.Options
	// The name the operator bound the page to is this computer's as well.
	if host, _, err := net.SplitHostPort(s.deps.ListenAddr); err == nil && host != "" {
		o.Names = []string{host}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.bearerMatches(r) {
			next.ServeHTTP(w, r)
			return
		}
		if err := hostguard.Check(r, o); err != nil {
			refuse(w, http.StatusForbidden, err.Error())
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			// A read from another page carries no Origin, but newer browsers
			// say where it comes from.
			switch r.Header.Get("Sec-Fetch-Site") {
			case "", "none", "same-origin":
			default:
				refuse(w, http.StatusForbidden, hostguard.ErrOrigin.Error())
				return
			}
			if r.ContentLength != 0 && r.Method != http.MethodGet && r.Method != http.MethodHead && !hostguard.JSONBody(r) {
				refuse(w, http.StatusUnsupportedMediaType, "the body must be JSON; send it with the header Content-Type: application/json")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func refuse(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
