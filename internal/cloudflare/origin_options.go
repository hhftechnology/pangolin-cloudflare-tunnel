package cloudflare

import (
	"encoding/json"
	"maps"
	"slices"
)

// OriginOptions is the bounded dashboard-editable subset of the Tunnel origin
// request. Integer durations use the Cloudflare API's seconds, not Go duration
// nanoseconds or locally managed YAML duration strings. Pointers distinguish
// an explicit zero/false/empty value from an inherited setting.
type OriginOptions struct {
	HTTPHostHeader         *string `json:"httpHostHeader,omitempty"`
	DisableChunkedEncoding *bool   `json:"disableChunkedEncoding,omitempty"`
	OriginServerName       *string `json:"originServerName,omitempty"`
	CAPool                 *string `json:"caPool,omitempty"`
	TLSTimeout             *int    `json:"tlsTimeout,omitempty"`
	NoTLSVerify            *bool   `json:"noTLSVerify,omitempty"`
	MatchSNIToHost         *bool   `json:"matchSNItoHost,omitempty"`
	HTTP2Origin            *bool   `json:"http2Origin,omitempty"`
	ConnectTimeout         *int    `json:"connectTimeout,omitempty"`
	KeepAliveTimeout       *int    `json:"keepAliveTimeout,omitempty"`
	KeepAliveConnections   *int    `json:"keepAliveConnections,omitempty"`
	TCPKeepAlive           *int    `json:"tcpKeepAlive,omitempty"`
	ProxyType              *string `json:"proxyType,omitempty"`
	NoHappyEyeballs        *bool   `json:"noHappyEyeballs,omitempty"`
}

func (o OriginOptions) Empty() bool { return o == (OriginOptions{}) }

// WithOverrides yields a snapshot of the selected values. It neither consults
// live profile defaults nor accepts arbitrary provider origin properties.
func (o OriginOptions) WithOverrides(v OriginOptions) OriginOptions {
	if v.HTTPHostHeader != nil {
		o.HTTPHostHeader = v.HTTPHostHeader
	}
	if v.DisableChunkedEncoding != nil {
		o.DisableChunkedEncoding = v.DisableChunkedEncoding
	}
	if v.OriginServerName != nil {
		o.OriginServerName = v.OriginServerName
	}
	if v.CAPool != nil {
		o.CAPool = v.CAPool
	}
	if v.TLSTimeout != nil {
		o.TLSTimeout = v.TLSTimeout
	}
	if v.NoTLSVerify != nil {
		o.NoTLSVerify = v.NoTLSVerify
	}
	if v.MatchSNIToHost != nil {
		o.MatchSNIToHost = v.MatchSNIToHost
	}
	if v.HTTP2Origin != nil {
		o.HTTP2Origin = v.HTTP2Origin
	}
	if v.ConnectTimeout != nil {
		o.ConnectTimeout = v.ConnectTimeout
	}
	if v.KeepAliveTimeout != nil {
		o.KeepAliveTimeout = v.KeepAliveTimeout
	}
	if v.KeepAliveConnections != nil {
		o.KeepAliveConnections = v.KeepAliveConnections
	}
	if v.TCPKeepAlive != nil {
		o.TCPKeepAlive = v.TCPKeepAlive
	}
	if v.ProxyType != nil {
		o.ProxyType = v.ProxyType
	}
	if v.NoHappyEyeballs != nil {
		o.NoHappyEyeballs = v.NoHappyEyeballs
	}
	return o
}

// ExtraKeys returns only the keys whose values this dashboard explicitly owns.
// The older first-class fields are merged separately by the reconciler.
func (o OriginOptions) ExtraKeys() []string { return slices.Sorted(maps.Keys(o.extras())) }

func (o OriginOptions) extras() map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	add := func(k string, v any) {
		// Every value is a pointer to a primitive; callers below have
		// checked it is non-nil. Such a value always marshals as JSON.
		b, err := json.Marshal(v)
		if err == nil {
			out[k] = b
		}
	}
	if o.HTTPHostHeader != nil && *o.HTTPHostHeader == "" {
		add("httpHostHeader", o.HTTPHostHeader)
	}
	if o.OriginServerName != nil && *o.OriginServerName == "" {
		add("originServerName", o.OriginServerName)
	}
	if o.MatchSNIToHost != nil && !*o.MatchSNIToHost {
		add("matchSNItoHost", o.MatchSNIToHost)
	}
	if o.DisableChunkedEncoding != nil {
		add("disableChunkedEncoding", o.DisableChunkedEncoding)
	}
	if o.CAPool != nil {
		add("caPool", o.CAPool)
	}
	if o.TLSTimeout != nil {
		add("tlsTimeout", o.TLSTimeout)
	}
	if o.ConnectTimeout != nil {
		add("connectTimeout", o.ConnectTimeout)
	}
	if o.KeepAliveTimeout != nil {
		add("keepAliveTimeout", o.KeepAliveTimeout)
	}
	if o.KeepAliveConnections != nil {
		add("keepAliveConnections", o.KeepAliveConnections)
	}
	if o.TCPKeepAlive != nil {
		add("tcpKeepAlive", o.TCPKeepAlive)
	}
	if o.ProxyType != nil {
		add("proxyType", o.ProxyType)
	}
	if o.NoHappyEyeballs != nil {
		add("noHappyEyeballs", o.NoHappyEyeballs)
	}
	return out
}

// ApplyOptions applies only dashboard-modelled settings. Access and any
// non-modelled provider options are outside this caller's authority.
func (o *OriginRequest) ApplyOptions(v OriginOptions) {
	if v.HTTPHostHeader != nil {
		o.HTTPHostHeader = *v.HTTPHostHeader
	}
	if v.OriginServerName != nil {
		o.OriginServerName = *v.OriginServerName
	}
	if v.MatchSNIToHost != nil {
		o.MatchSNIToHost = *v.MatchSNIToHost
	}
	if v.NoTLSVerify != nil {
		o.NoTLSVerify = v.NoTLSVerify
	}
	if v.HTTP2Origin != nil {
		o.HTTP2Origin = v.HTTP2Origin
	}
	o.extra = maps.Clone(o.extra)
	if o.extra == nil {
		o.extra = map[string]json.RawMessage{}
	}
	maps.Copy(o.extra, v.extras())
}

// MergeOptionExtras keeps external origin settings and clears only settings
// recorded in a successful or staged managed route receipt. Never pass
// provider-supplied dynamic keys as owned.
func (o *OriginRequest) MergeOptionExtras(wanted OriginRequest, previous, next []string) {
	o.extra = maps.Clone(o.extra)
	if o.extra == nil {
		o.extra = map[string]json.RawMessage{}
	}
	for _, name := range previous {
		if dashboardExtra(name) {
			delete(o.extra, name)
		}
	}
	for _, name := range next {
		if raw, ok := wanted.extra[name]; ok && dashboardExtra(name) {
			o.extra[name] = raw
		}
	}
}

func dashboardExtra(name string) bool {
	switch name {
	case "httpHostHeader", "originServerName", "matchSNItoHost", "disableChunkedEncoding", "caPool", "tlsTimeout", "connectTimeout",
		"keepAliveTimeout", "keepAliveConnections", "tcpKeepAlive", "proxyType", "noHappyEyeballs":
		return true
	}
	return false
}
