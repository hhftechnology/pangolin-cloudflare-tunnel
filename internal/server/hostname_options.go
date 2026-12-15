package server

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/cloudflare"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/config"
	"github.com/hhftechnology/pangolin-cloudflare-tunnel/internal/store"
)

const maxOriginTimeoutSeconds = 86400
const maxKeepAliveConnections = 10000

var connectorDrivePath = regexp.MustCompile(`^[A-Za-z]:[/\\]`)

func validOriginOptions(o cloudflare.OriginOptions) error {
	if p := o.HTTPHostHeader; p != nil && *p != "" {
		if len(*p) > 253 || !hostPort.MatchString(*p) || !validOriginPort(*p) {
			return errors.New("HTTP Host Header must be a hostname or address, optionally with a port")
		}
	}
	if s := o.OriginServerName; s != nil && *s != "" {
		if len(*s) > 253 || !validOriginDNS(*s) {
			return errors.New("the origin server name must be a hostname without a port")
		}
	}
	if p := o.CAPool; p != nil && *p != "" {
		v := *p
		// A CA path belongs to cloudflared's filesystem; the manager
		// forwards a bounded string and never opens or resolves the path.
		path := strings.ReplaceAll(v, "\\", "/")
		abs := strings.HasPrefix(v, "/") || connectorDrivePath.MatchString(v)
		rootOnly := path == "/" || (connectorDrivePath.MatchString(v) && len(path) == 3)
		ext := strings.ToLower(path)
		cert := strings.HasSuffix(ext, ".pem") || strings.HasSuffix(ext, ".crt") || strings.HasSuffix(ext, ".cer")
		if !abs || rootOnly || !cert || len(v) > 512 || strings.HasPrefix(path, "//") ||
			strings.IndexFunc(v, unicode.IsControl) >= 0 || strings.Contains(v, "://") ||
			strings.Contains("/"+path+"/", "/../") {
			return errors.New("CA Pool must be an absolute connector-local .pem, .crt or .cer file path")
		}
	}
	for _, p := range []*int{o.TLSTimeout, o.ConnectTimeout, o.KeepAliveTimeout, o.TCPKeepAlive} {
		if p != nil && (*p < 1 || *p > maxOriginTimeoutSeconds) {
			return errors.New("origin timeouts and intervals must be whole seconds from 1 to 86400")
		}
	}
	if p := o.KeepAliveConnections; p != nil && (*p < 0 || *p > maxKeepAliveConnections) {
		return errors.New("Keep-Alive Connections must be from 0 to 10000")
	}
	if p := o.ProxyType; p != nil && *p != "" && *p != "socks" {
		return errors.New("the proxy type must be regular or SOCKS5")
	}
	return nil
}

func validOriginPort(s string) bool {
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		return true // bracketed address without a port
	}
	if !strings.Contains(s, ":") {
		return true
	}
	i := strings.LastIndexByte(s, ':')
	p, err := strconv.Atoi(s[i+1:])
	return err == nil && p > 0 && p <= 65535
}

func validOriginDNS(s string) bool {
	s = strings.TrimSuffix(s, ".")
	if s == "" {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func validateRoutePath(host, service, path string) error {
	if path == "" {
		return nil
	}
	if len(path) > 512 || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return errors.New("the path must be a regular expression of at most 512 bytes with no control characters")
	}
	if strings.Contains(host, "*") || (!strings.HasPrefix(service, "https://") && !strings.HasPrefix(service, "http://")) {
		return errors.New("the path applies only to exact HTTP(S) hostnames")
	}
	if _, err := regexp.Compile(path); err != nil {
		return errors.New("the path must be a valid RE2 regular expression")
	}
	return nil
}

type hostnameDefaultsView struct {
	OriginOptions cloudflare.OriginOptions `json:"originOptions,omitzero"`
}

func (s *Server) hostnameDefaults(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, hostnameDefaultsView{OriginOptions: s.opt.Store.Snapshot().OriginDefaults})
}

func (s *Server) setHostnameDefaults(w http.ResponseWriter, r *http.Request) {
	if s.opt.Config.Dashboard.Auth != config.AuthPassword || r.Header.Get("Origin") == "" ||
		!s.opt.Store.Persistent() || s.opt.Config.DryRun {
		writeError(w, http.StatusForbidden, "setting per-profile defaults requires a same-origin dashboard session and persistent live configuration")
		return
	}
	var in hostnameDefaultsView
	if !readJSON(w, r, &in) {
		return
	}
	if err := validOriginOptions(in.OriginOptions); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ok := false
	s.opt.Engine.Exclusive(func() {
		ok = s.update(w, func(st *store.State) error {
			st.OriginDefaults = in.OriginOptions
			return nil
		})
	})
	if !ok {
		return
	}
	// New defaults do not initiate a sync or change existing snapshots.
	writeJSON(w, http.StatusOK, in)
}
