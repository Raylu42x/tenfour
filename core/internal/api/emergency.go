package api

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"net/http"
	"strings"

	"tenfour/internal/mesh"
)

//go:embed web/emergency.html
var emergencyHTML []byte

// EmergencyHandler serves the emergency page and its API, all under
// /e/<secret path>/. Meant to sit behind Tailscale Funnel (public HTTPS);
// listen on 127.0.0.1 only. Anything else is a 404, so the link can't be
// found by scanning.
func EmergencyHandler(n *mesh.Node) http.Handler {
	send := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("content-type", "application/json")
		w.Header().Set("cache-control", "no-store")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-content-type-options", "nosniff")
		w.Header().Set("referrer-policy", "no-referrer")
		w.Header().Set("x-frame-options", "DENY")
		path := n.EmergencyPath()
		rest, ok := strings.CutPrefix(r.URL.Path, "/e/")
		if !ok || path == "" {
			http.NotFound(w, r)
			return
		}
		secret, sub, _ := strings.Cut(rest, "/")
		if subtle.ConstantTimeCompare([]byte(secret), []byte(path)) != 1 {
			http.NotFound(w, r)
			return
		}
		token := r.Header.Get("X-Session")
		if r.Method == "POST" && r.Header.Get("X-Tenfour") != "1" {
			http.Error(w, "forbidden", 403)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		switch {
		case r.Method == "GET" && sub == "":
			w.Header().Set("content-type", "text/html; charset=utf-8")
			w.Header().Set("cache-control", "no-store")
			w.Header().Set("content-security-policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'")
			w.Write(emergencyHTML)
		case r.Method == "GET" && sub == "status":
			send(w, 200, n.EmergencyStatusFor(token))
		case r.Method == "POST" && sub == "unlock":
			var req struct{ Key string }
			json.NewDecoder(r.Body).Decode(&req)
			t, err := n.UnlockEmergency(req.Key)
			if err != nil {
				send(w, 400, map[string]string{"error": err.Error()})
				return
			}
			send(w, 200, map[string]string{"token": t})
		case r.Method == "POST" && sub == "send":
			var req mesh.AlertReq
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				send(w, 400, map[string]string{"error": "bad request"})
				return
			}
			req.Strict, req.TTLHours = false, 0
			id, err := n.EmergencySend(token, req)
			if err != nil {
				send(w, 400, map[string]string{"error": err.Error()})
				return
			}
			send(w, 200, map[string]string{"id": id})
		case r.Method == "POST" && sub == "end":
			n.EndEmergency(token)
			send(w, 200, map[string]bool{"ok": true})
		default:
			http.NotFound(w, r)
		}
	})
}
