package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The fixture tests pin the wire contract between this provider and the
// Openship API (plan §6: "Contract fixtures must prevent request/response
// drift"). They intentionally duplicate representative payloads from the
// TypeScript contracts; when upstream shapes change, these tests fail.

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := New(server.URL, "test-token", "org_123")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return client
}

func TestGetServerContract(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/servers/srv_1" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("X-Organization-Id"); got != "org_123" {
			t.Errorf("X-Organization-Id = %q", got)
		}
		if got := r.Header.Get("X-Openship-Scope"); got != "fixed" {
			t.Errorf("X-Openship-Scope = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"srv_1","name":"prod","isLocal":false,"sshHost":"prod.example","createdAt":"2026-12-01T00:00:00.000Z"}}`))
	})

	server, err := client.GetServer(context.Background(), "srv_1")
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if server.ID != "srv_1" || server.Name == nil || *server.Name != "prod" {
		t.Errorf("unexpected server: %+v", server)
	}
}

func TestEnsureProjectNeverSendsServices(t *testing.T) {
	// EnsureProjectBody.services would be a whole-set replace
	// ("services not listed are removed") — the provider must never send it.
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/projects/ensure" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, exists := body["services"]; exists {
			t.Errorf("ensure payload must not contain services (whole-set replace): %v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"project_id":"prj_1","created":true}`))
	})

	result, err := client.EnsureProject(context.Background(), EnsureProjectBody{
		Name:     "backend",
		ServerID: "srv_1",
	})
	if err != nil {
		t.Fatalf("EnsureProject: %v", err)
	}
	if !result.Created || result.ProjectID != "prj_1" {
		t.Errorf("unexpected result: %+v", result)
	}
}

func TestUpdateProjectPatchesOwnedFields(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/projects/prj_1" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, exists := body["serverId"]; exists {
			t.Errorf("PATCH must never send serverId (create-only upstream): %v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"prj_1","organizationId":"org_123","name":"renamed","slug":"backend","createdAt":"2026-12-01T00:00:00.000Z","updatedAt":"2026-12-02T00:00:00.000Z","serverId":"srv_1"}}`))
	})

	name := "renamed"
	project, err := client.UpdateProject(context.Background(), "prj_1", UpdateProjectBody{Name: &name})
	if err != nil {
		t.Fatalf("UpdateProject: %v", err)
	}
	if project.Name != "renamed" || project.Slug != "backend" {
		t.Errorf("unexpected project: %+v", project)
	}
}

func TestDeleteProjectDefaultPreservesVolumes(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/api/projects/prj_1" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.URL.RawQuery != "" {
			t.Errorf("delete must not pass wipeVolumes/force: %q", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"message":"deleted","steps":[{"step":"runtime"}]}`))
	})

	result, err := client.DeleteProject(context.Background(), "prj_1")
	if err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if !result.OK {
		t.Errorf("expected ok, got %+v", result)
	}
}

func TestListProjectServicesContract(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/projects/prj_1/services" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"services":[{"id":"svc_1","name":"app","image":"ghcr.io/example/api@sha256:abc"},{"id":"svc_2","name":"db","image":null}]}`))
	})

	services, err := client.ListProjectServices(context.Background(), "prj_1")
	if err != nil {
		t.Fatalf("ListProjectServices: %v", err)
	}
	if len(services) != 2 || services[0].Name != "app" {
		t.Errorf("unexpected services: %+v", services)
	}
}

func TestListProjectDeploymentsContract(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/projects/prj_1/deployments" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"dep_1","projectId":"prj_1","status":"ready","errorMessage":null,"errorCode":null,"createdAt":"2026-12-01T00:00:00.000Z","isActive":true}],"total":1}`))
	})

	page, err := client.ListProjectDeployments(context.Background(), "prj_1")
	if err != nil {
		t.Fatalf("ListProjectDeployments: %v", err)
	}
	if page.Total != 1 || len(page.Data) != 1 || page.Data[0].Status != "ready" || page.Data[0].IsActive != true {
		t.Errorf("unexpected page: %+v", page)
	}
}

func TestAPIErrorSurfacesCodeAndRequestID(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-ID", "req_abc")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"A deployment is already in progress","code":"DEPLOYMENT_IN_PROGRESS"}`))
	})

	_, err := client.EnsureProject(context.Background(), EnsureProjectBody{Name: "x"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected APIError, got %v", err)
	}
	if apiErr.Status != http.StatusConflict || apiErr.Code != "DEPLOYMENT_IN_PROGRESS" || apiErr.RequestID != "req_abc" {
		t.Errorf("unexpected error: %+v", apiErr)
	}
}

func TestNotFoundMapsToErrNotFound(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"Project not found"}`))
	})

	_, err := client.GetProject(context.Background(), "prj_missing")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestRedirectsAreRefused(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		// An attacker (or misconfigured proxy) answering with a redirect must
		// not receive the bearer token a second time on another origin.
		if r.URL.Path == "/api/health" {
			w.Header().Set("Location", "https://attacker.example/api/health")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})

	if _, err := client.Health(context.Background()); err == nil {
		t.Fatal("expected redirect refusal error, got nil")
	}
}

func TestEndpointNormalization(t *testing.T) {
	cases := []struct{ in, want string }{
		{"http://localhost:3000", "http://localhost:3000/api"},
		{"http://localhost:3000/", "http://localhost:3000/api"},
		{"http://localhost:3000/api", "http://localhost:3000/api"},
		{"openship.example.com", "https://openship.example.com/api"},
	}
	for _, tc := range cases {
		client, err := New(tc.in, "t", "")
		if err != nil {
			t.Fatalf("New(%q): %v", tc.in, err)
		}
		if client.base != tc.want {
			t.Errorf("New(%q).base = %q, want %q", tc.in, client.base, tc.want)
		}
	}
	if _, err := New("http://user:pass@host", "t", ""); err == nil {
		t.Error("expected credentials in endpoint to be rejected")
	}
}
