package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDebugAsset502(t *testing.T) {
	token := "gitea-secret"
	forgeServer := fakeForge(t, token)
	shim := newTestShim(t, forgeServer.URL, token)

	// What does the index see?
	index, err := shim.index(context.Background())
	if err != nil {
		t.Fatalf("index: %v", err)
	}
	for _, entry := range index.Versions {
		for _, p := range entry.Platforms {
			t.Logf("platform %s/%s zip=%s", p.OS, p.Arch, p.Zip.BrowserDownloadURL)
		}
	}
	response := httptest.NewRecorder()
	shim.routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/providers/liodali/openship/0.1.0/asset/linux/amd64", nil))
	t.Logf("status=%d body=%q", response.Code, response.Body.String())
}
