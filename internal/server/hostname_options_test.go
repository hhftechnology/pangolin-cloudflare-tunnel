package server

import (
	"net/http"
	"testing"
)

func TestOriginDefaultsRequireScopedSessionAndDoNotTriggerSync(t *testing.T) {
	h := newHarness(t, testConfig("password", password), nil)
	body := map[string]any{"originOptions": map[string]any{"http2Origin": true, "connectTimeout": 30}}
	for _, tc := range []struct {
		hdr  map[string]string
		code int
	}{
		{nil, http.StatusUnauthorized},
		{map[string]string{}, http.StatusForbidden},
		{map[string]string{"Origin": "https://other.example"}, http.StatusForbidden},
		{map[string]string{"Origin": h.srv.URL}, http.StatusOK},
	} {
		resp, result := h.do(http.MethodPut, "/api/hostname-defaults", body, tc.hdr)
		if resp.StatusCode != tc.code {
			t.Fatalf("response = %d %+v, want %d", resp.StatusCode, result, tc.code)
		}
		if tc.code == http.StatusUnauthorized {
			h.login()
		}
	}
	if h.engine.triggered() != 0 {
		t.Fatal("editing profile defaults triggered a live sync")
	}
	resp, data := h.do(http.MethodGet, "/api/hostname-defaults", nil, nil)
	opts, ok := data["originOptions"].(map[string]any)
	if resp.StatusCode != http.StatusOK || !ok || opts["http2Origin"] != true || opts["connectTimeout"] != float64(30) {
		t.Fatalf("default settings response %d %+v", resp.StatusCode, data)
	}
}

func TestHostnameSettingsValidationAndExplicitFalse(t *testing.T) {
	h := newHarness(t, testConfig("password", password), nil)
	h.login()
	for _, invalid := range []map[string]any{
		{"path": "(?=not-re2)"},
		{"hostname": "*.example.com", "path": "^/v1"},
		{"service": "tcp://db:3306", "path": "^/v1"},
		{"originOptions": map[string]any{"tlsTimeout": "10s"}},
		{"originOptions": map[string]any{"tlsTimeout": 0}},
		{"originOptions": map[string]any{"connectTimeout": 86401}},
		{"originOptions": map[string]any{"keepAliveConnections": -1}},
		{"originOptions": map[string]any{"proxyType": "socks5"}},
		{"originOptions": map[string]any{"caPool": "../../internal-ca.pem"}},
		{"originOptions": map[string]any{"httpHostHeader": "app\r\nInjected"}},
		{"originOptions": map[string]any{"originServerName": "https://app.example.com"}},
		{"originOptions": map[string]any{"access": map[string]any{"required": false}}},
	} {
		rule := map[string]any{"hostname": "app.example.com", "service": "https://app:443"}
		for k, v := range invalid {
			rule[k] = v
		}
		resp, data := h.do(http.MethodPost, "/api/rules", rule, nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("accepted invalid field %+v: %d %+v", invalid, resp.StatusCode, data)
		}
	}
	rule := map[string]any{"hostname": "app.example.com", "service": "https://app:443", "path": "^/a(/|$)",
		"originOptions": map[string]any{"http2Origin": false, "matchSNItoHost": false, "caPool": "/usr/share/cloudflared/ca.pem", "keepAliveConnections": 0, "proxyType": "socks"}}
	resp, data := h.do(http.MethodPost, "/api/rules", rule, nil)
	opts, ok := data["originOptions"].(map[string]any)
	if resp.StatusCode != http.StatusCreated || !ok || data["path"] != rule["path"] ||
		opts["http2Origin"] != false || opts["matchSNItoHost"] != false || opts["keepAliveConnections"] != float64(0) {
		t.Fatalf("valid rule failed %d %+v", resp.StatusCode, data)
	}
}
