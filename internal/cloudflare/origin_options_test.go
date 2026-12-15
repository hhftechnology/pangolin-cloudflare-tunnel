package cloudflare

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestOriginOptionsPreserveExplicitEmptyFalseAndNumericSeconds(t *testing.T) {
	empty, off, seconds, zero := "", false, 30, 0
	options := OriginOptions{HTTPHostHeader: &empty, OriginServerName: &empty, MatchSNIToHost: &off,
		HTTP2Origin: &off, ConnectTimeout: &seconds, KeepAliveConnections: &zero}
	var before OriginRequest
	if err := json.Unmarshal([]byte(`{"providerField":{"version":9007199254740993},"access":{"required":true}}`), &before); err != nil {
		t.Fatal(err)
	}
	before.ApplyOptions(options)
	a, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	var echo OriginRequest
	if err := json.Unmarshal(a, &echo); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(echo)
	if err != nil {
		t.Fatal(err)
	}
	if !before.Same(echo) || string(a) != string(b) {
		t.Fatalf("provider echo drifted: sent %s, echoed %s", a, b)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"httpHostHeader": `""`, "originServerName": `""`, "matchSNItoHost": "false",
		"http2Origin": "false", "connectTimeout": "30", "keepAliveConnections": "0",
		"providerField": `{"version":9007199254740993}`, "access": `{"required":true}`}
	fields := map[string]string{}
	for k, v := range got {
		fields[k] = string(v)
	}
	if !reflect.DeepEqual(fields, want) {
		t.Fatalf("wire fields = %+v, want %+v", fields, want)
	}
}
