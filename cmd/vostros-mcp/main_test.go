package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestForwardAndResolveToken(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	credsPath := filepath.Join(dir, "creds.json")
	if err := os.WriteFile(credsPath, []byte(`{"api_token":"vst_bridge_secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VOSTROS_TOKEN", "")
	tok := resolveToken(credsPath)
	if tok != "vst_bridge_secret" {
		t.Fatalf("resolveToken got %q", tok)
	}

	body, status, err := forward(srv.Client(), srv.URL, tok, []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil || status != 200 || gotAuth != "Bearer vst_bridge_secret" || len(body) == 0 {
		t.Fatalf("forward failed: status=%d auth=%q body=%q err=%v", status, gotAuth, string(body), err)
	}
}
