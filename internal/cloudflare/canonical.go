package cloudflare

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// CanonicalIngress preserves first-match rule order while making JSON object
// key order irrelevant, including within provider-supplied raw fields.
func CanonicalIngress(rules []IngressRule) ([]byte, error) {
	raw, err := json.Marshal(rules)
	if err != nil {
		return nil, fmt.Errorf("encode ingress: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return nil, fmt.Errorf("decode ingress: %w", err)
	}
	canonical, err := json.Marshal(tree)
	if err != nil {
		return nil, fmt.Errorf("canonicalize ingress: %w", err)
	}
	return canonical, nil
}
