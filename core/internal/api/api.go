// Package api is the local-only HTTP API (127.0.0.1). The Mac app talks to
// it, and it also serves a small page for devices that only have a browser
// (the Pi kiosk). Host-header check blocks DNS rebinding; writes need an
// X-Tenfour header so web pages can't post to it cross-site.
package api

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"tenfour/internal/mesh"
)

//go:embed web/index.html
var indexHTML []byte

func Handler(n *mesh.Node) http.Handler {
	mux := http.NewServeMux()
	send := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	fail := func(w http.ResponseWriter, err error) { send(w, 400, map[string]string{"error": err.Error()}) }

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/html; charset=utf-8")
		w.Header().Set("cache-control", "no-store")
		w.Write(indexHTML)
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) { send(w, 200, n.View()) })
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no streaming", 500)
			return
		}
		w.Header().Set("content-type", "text/event-stream")
		w.Header().Set("cache-control", "no-store")
		ch, unsub := n.Subscribe()
		defer unsub()
		if r.Header.Get("X-Tenfour-Client") == "app" {
			defer n.AppAttach()()
		}
		fmt.Fprint(w, "data: hello\n\n")
		fl.Flush()
		keep := time.NewTicker(25 * time.Second)
		defer keep.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ch:
				time.Sleep(150 * time.Millisecond) // coalesce bursts
				select {
				case <-ch:
				default:
				}
				fmt.Fprint(w, "data: change\n\n")
				fl.Flush()
			case <-keep.C:
				fmt.Fprint(w, ": keepalive\n\n")
				fl.Flush()
			}
		}
	})
	post := func(path string, h func(w http.ResponseWriter, r *http.Request)) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Tenfour") != "1" {
				send(w, 403, map[string]string{"error": "missing X-Tenfour header"})
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 100_000)
			h(w, r)
		})
	}
	post("/api/send", func(w http.ResponseWriter, r *http.Request) {
		var req mesh.AlertReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail(w, err)
			return
		}
		e, err := n.SendAlert(req)
		if err != nil {
			fail(w, err)
			return
		}
		send(w, 200, map[string]string{"id": e.ID()})
	})
	post("/api/receipt", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ID, Level string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail(w, err)
			return
		}
		if err := n.SendReceipt(req.ID, req.Level); err != nil {
			fail(w, err)
			return
		}
		send(w, 200, map[string]bool{"ok": true})
	})
	post("/api/invite", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Kind, Role, AccountName, ForAccount string
			TTLHours                            float64
			Code                                mesh.CardCode
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail(w, err)
			return
		}
		code, err := n.CreateInvite(req.Kind, req.Role, req.AccountName, req.TTLHours, mesh.InviteOpts{Code: req.Code, ForAccount: req.ForAccount})
		if err != nil {
			fail(w, err)
			return
		}
		send(w, 200, map[string]string{"code": code})
	})
	post("/api/revoke", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Device string
			Code   mesh.CardCode
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail(w, err)
			return
		}
		if err := n.RevokeDevice(req.Device, req.Code); err != nil {
			fail(w, err)
			return
		}
		send(w, 200, map[string]bool{"ok": true})
	})

	// New code card. The codes are in this response only; nothing keeps them.
	post("/api/card", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Old []mesh.CardCode }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail(w, err)
			return
		}
		codes, err := n.NewCard(req.Old)
		if err != nil {
			fail(w, err)
			return
		}
		send(w, 200, map[string]any{"codes": codes})
	})
	post("/api/emergency-setup", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Code, Key    string
			Max, Minutes int
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail(w, err)
			return
		}
		path, err := n.SetupEmergency(req.Code, req.Key, req.Max, req.Minutes)
		if err != nil {
			fail(w, err)
			return
		}
		send(w, 200, map[string]string{"path": path})
	})
	mux.HandleFunc("GET /api/ask-code", func(w http.ResponseWriter, r *http.Request) {
		send(w, 200, map[string]int{"n": n.AskCode()})
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		host = strings.Trim(host, "[]")
		if host != "127.0.0.1" && host != "localhost" && host != "::1" {
			http.Error(w, "forbidden", 403)
			return
		}
		// Lets the CLI and app confirm they reached the node for *their* data dir.
		w.Header().Set("X-Tenfour-Device", n.Me)
		mux.ServeHTTP(w, r)
	})
}

// Serve listens on 127.0.0.1:port.
func Serve(n *mesh.Node, port int) (net.Listener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return nil, err
	}
	go http.Serve(ln, Handler(n))
	return ln, nil
}

// ServeEmergency serves the emergency page on 127.0.0.1 (put Tailscale
// Funnel in front of it). It answers 404 to everything until set up.
func ServeEmergency(n *mesh.Node, port int) (net.Listener, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: EmergencyHandler(n), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second}
	go srv.Serve(ln)
	return ln, nil
}
