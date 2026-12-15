package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAccessControlsStorageRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(func(doc *State) error {
		doc.AccessDefault = AccessDefault{PolicyID: "lab-policy", PolicyDigest: "reviewed"}
		doc.AccessModes["hold.example.test"] = "unpublished"
		doc.AccessModes["intent.example.test"] = "public"
		doc.AccessPublicRoutes["intent.example.test"] = strings.Repeat("a", 64)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	next, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	copy := next.Snapshot()
	if copy.Version != 3 || copy.AccessModes["hold.example.test"] != "unpublished" ||
		copy.AccessModes["intent.example.test"] != "public" || copy.AccessDefault.PolicyID != "lab-policy" {
		t.Fatalf("durable state missing: %+v", copy)
	}
	copy.AccessModes["hold.example.test"] = "exclude"
	if next.Snapshot().AccessModes["hold.example.test"] != "unpublished" {
		t.Fatal("snapshot exposed mutable host modes")
	}
	for _, json := range []string{
		`{"version":2,"accessModes":{"held.example.test":"unpublished"}}`,
		`{"version":3,"accessModes":{"held.example.test":"unknown"}}`,
		`{"version":3,"accessDefault":{"policyId":"unverified"}}`,
		`{"version":3}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(json), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Open(dir); err == nil {
			t.Fatalf("unsafe incompatible state accepted: %s", json)
		}
	}
}
