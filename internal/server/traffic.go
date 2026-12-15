package server

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/traffic"
)

type TrafficSnapshots interface {
	Demand()
	View(window string) *traffic.View
}

func (s *Server) trafficTree(w http.ResponseWriter, r *http.Request) {
	s.serveTraffic(w, r, false)
}

func (s *Server) trafficSeries(w http.ResponseWriter, r *http.Request) {
	s.serveTraffic(w, r, true)
}

func (s *Server) serveTraffic(w http.ResponseWriter, r *http.Request, series bool) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "a same-origin dashboard request is required")
		return
	}
	if len(r.URL.RawQuery) > 2048 {
		writeError(w, http.StatusBadRequest, "invalid traffic query")
		return
	}
	q := r.URL.Query()
	if len(q["window"]) != 1 || (series && len(q["node"]) != 1) {
		writeError(w, http.StatusBadRequest, "invalid traffic query")
		return
	}
	window, node := q.Get("window"), q.Get("node")
	if (window != "1h" && window != "24h" && window != "7d") || (series && (node == "" || len(node) > 1024)) {
		writeError(w, http.StatusBadRequest, "invalid traffic window or node")
		return
	}
	if s.opt.Traffic == nil {
		if series && node != "all" {
			writeError(w, http.StatusNotFound, "traffic node not found")
			return
		}
		if series {
			writeTrafficJSON(w, r, []byte(`{"buckets":[]}`), "")
		} else {
			writeTrafficJSON(w, r, []byte(`{"nodes":[{"id":"all","kind":"all","label":"All tunnels","state":"unavailable","reason":"Analytics requires a password-protected dashboard","requests":0,"bytes":0,"clientErrors":0,"serverErrors":0,"requestsPerMin":0,"mbps":0}]}`), "")
		}
		return
	}
	if !series {
		s.opt.Traffic.Demand()
	}
	view := s.opt.Traffic.View(window)
	if view == nil {
		if series && node != "all" {
			writeError(w, http.StatusNotFound, "traffic node not found")
			return
		}
		if series {
			writeTrafficJSON(w, r, []byte(`{"buckets":[]}`), "")
		} else {
			writeTrafficJSON(w, r, []byte(`{"nodes":[{"id":"all","kind":"all","label":"All tunnels","state":"loading","requests":0,"bytes":0,"clientErrors":0,"serverErrors":0,"requestsPerMin":0,"mbps":0}]}`), "")
		}
		return
	}
	if series {
		data, ok := view.Series(node)
		if !ok {
			writeError(w, http.StatusNotFound, "traffic node not found")
			return
		}
		writeTrafficJSON(w, r, data, fmt.Sprintf("%x", sha256.Sum256(data)))
		return
	}
	writeTrafficJSON(w, r, view.Tree, view.ETag)
}

func writeTrafficJSON(w http.ResponseWriter, r *http.Request, data []byte, etag string) {
	if etag != "" {
		tag := `"` + strings.Trim(etag, `"`) + `"`
		w.Header().Set("ETag", tag)
		for candidate := range strings.SplitSeq(r.Header.Get("If-None-Match"), ",") {
			candidate = strings.TrimPrefix(strings.TrimSpace(candidate), "W/")
			if candidate == tag || candidate == "*" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data) // a disconnected dashboard cannot use a second response
}
