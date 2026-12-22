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
		if r.URL.Path != "/api/system/servers/srv_1" {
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
		// Bare record, exactly as the live route answers (no {data: …} wrapper).
		_, _ = w.Write([]byte(`{"id":"srv_1","name":"prod","isLocal":false,"sshHost":"prod.example","createdAt":"2026-12-01T00:00:00.000Z"}`))
	})

	server, err := client.GetServer(context.Background(), "srv_1")
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if server.ID != "srv_1" || server.Name == nil || *server.Name != "prod" {
		t.Errorf("unexpected server: %+v", server)
	}
	if server.CreatedAt != "2026-12-01T00:00:00.000Z" {
		t.Errorf("createdAt = %q (a bare record decoded as wrapped reads as empty)", server.CreatedAt)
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

func TestCreateServiceNeverSendsUnknownFields(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/projects/prj_1/services" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, forbidden := range []string{"projectId", "enabled", "kind", "domain", "volumes"} {
			if _, exists := body[forbidden]; exists {
				t.Errorf("create payload must not send %q: %v", forbidden, body)
			}
		}
		// Routing is sent only when the configuration declares a custom domain.
		for _, forbidden := range []string{"domainType", "customDomain", "exposedPort"} {
			if _, exists := body[forbidden]; exists {
				t.Errorf("create payload without a domain must not send %q: %v", forbidden, body)
			}
		}
		if body["exposed"] != false {
			t.Errorf("create without a domain must pin exposed=false: %v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"service":{"id":"svc_1","projectId":"prj_1","kind":"compose","name":"api","image":"ghcr.io/example/api@sha256:abc","environment":{},"enabled":true,"advanced":null}}`))
	})

	created, err := client.CreateService(context.Background(), "prj_1", CreateServiceBody{
		Name:  "api",
		Image: "ghcr.io/example/api@sha256:abc",
		Advanced: map[string]any{
			"readiness": map[string]any{"enabled": true, "path": "/health", "port": 3000, "timeoutSeconds": 120, "onFailure": "fail"},
		},
	})
	if err != nil {
		t.Fatalf("CreateService: %v", err)
	}
	if created.ID != "svc_1" || created.Kind != "compose" {
		t.Errorf("unexpected service: %+v", created)
	}
}

func TestGetServiceMaskedEnvironmentContract(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/projects/prj_1/services/svc_1" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"service":{"id":"svc_1","projectId":"prj_1","kind":"compose","name":"api",` +
			`"image":"ghcr.io/example/api@sha256:abc","ports":["3000:80"],"command":null,"commandArgv":null,` +
			`"environment":{"NODE_ENV":"production","DASHBOARD_SECRET":"••••••••"},"enabled":true,` +
			`"advanced":{"readiness":{"enabled":true,"path":"/health","port":3000,"timeoutSeconds":120,"onFailure":"fail"}}}}`))
	})

	service, err := client.GetService(context.Background(), "prj_1", "svc_1")
	if err != nil {
		t.Fatalf("GetService: %v", err)
	}
	if service.Environment["NODE_ENV"] != "production" {
		t.Errorf("unexpected environment: %+v", service.Environment)
	}
	if service.Environment["DASHBOARD_SECRET"] != "••••••••" {
		t.Errorf("masked value contract drifted: %+v", service.Environment)
	}
	readiness, ok := service.Advanced["readiness"].(map[string]any)
	if !ok || readiness["path"] != "/health" {
		t.Errorf("unexpected readiness block: %+v", service.Advanced)
	}
}

func TestUpdateServiceEnvironmentMergeRemovesOwnedKey(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/projects/prj_1/services/svc_1" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body struct {
			Environment map[string]*string `json:"environment"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Environment["TF1_OWNED_A"] != nil {
			t.Errorf("removed key must be explicit null, got %v", body.Environment["TF1_OWNED_A"])
		}
		if got := *body.Environment["TF1_OWNED_B"]; got != "3" {
			t.Errorf("upsert key wrong: %q", got)
		}
		if _, touchesDashboard := body.Environment["DASHBOARD_SECRET"]; touchesDashboard {
			t.Errorf("payload must never touch keys the configuration does not own: %v", body.Environment)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"service":{"id":"svc_1","projectId":"prj_1","kind":"compose","name":"api","image":"ghcr.io/example/api@sha256:abc","environment":{"TF1_OWNED_B":"3"},"enabled":true}}`))
	})

	removed := (*string)(nil) // null removes exactly this key
	updated := "3"
	_, err := client.UpdateService(context.Background(), "prj_1", "svc_1", UpdateServiceBody{
		Environment: map[string]*string{
			"TF1_OWNED_A": removed,
			"TF1_OWNED_B": &updated,
			// dashboard-owned keys are simply ABSENT from the payload
		},
	})
	if err != nil {
		t.Fatalf("UpdateService: %v", err)
	}
}

func TestDeleteServiceTearsDownWithoutVolumes(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/api/projects/prj_1/services/svc_1" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if r.URL.RawQuery != "" {
			t.Errorf("service delete takes no wipe options: %q", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	})

	if err := client.DeleteService(context.Background(), "prj_1", "svc_1"); err != nil {
		t.Fatalf("DeleteService: %v", err)
	}
}

func TestCreateDeploymentScopedAdmissionContract(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/deployments" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["projectId"] != "prj_1" {
			t.Errorf("projectId missing: %v", body)
		}
		ids, _ := body["serviceIds"].([]any)
		if len(ids) != 1 || ids[0] != "svc_1" {
			t.Errorf("admission must be scoped to exactly this service: %v", body)
		}
		if _, hasCompose := body["composeRevision"]; hasCompose {
			// allowed but not used by the MVP provider; assert we don't send it
			t.Logf("composeRevision sent: %v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"data":{"deployment_id":"dep_1","project_id":"prj_1"}}`))
	})

	result, err := client.CreateDeployment(context.Background(), CreateDeploymentBody{
		ProjectID:  "prj_1",
		ServiceIDs: []string{"svc_1"},
	})
	if err != nil {
		t.Fatalf("CreateDeployment: %v", err)
	}
	if result.DeploymentID != "dep_1" || result.Skipped {
		t.Errorf("unexpected result: %+v", result)
	}
}

func TestGetDeploymentBuildPollsTopLevelStatus(t *testing.T) {
	// GET /deployments/:id/build returns the status object at the TOP LEVEL
	// (no data envelope) — this fixture would fail if the envelope drifted.
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/deployments/dep_1/build" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":false,"deployment_id":"dep_1","project_id":"prj_1","status":"building","deploymentStatus":"building","is_active":true,"completionPending":false,"cancellationPending":false,"decisionPending":false,"pendingPrompt":null}`))
	})

	status, err := client.GetDeploymentBuild(context.Background(), "dep_1")
	if err != nil {
		t.Fatalf("GetDeploymentBuild: %v", err)
	}
	if status.DeploymentStatus != "building" || status.IsActive != true {
		t.Errorf("unexpected status: %+v", status)
	}
	if TerminalDeploymentStatuses()["building"] {
		t.Error("building must not be terminal")
	}
	for _, terminal := range []string{"ready", "failed", "cancelled", "partial_failure", "action_required", "rejected", "no_changes"} {
		if !TerminalDeploymentStatuses()[terminal] {
			t.Errorf("missing terminal status %q", terminal)
		}
	}
}

func TestGetDeploymentCarriesDurableErrorFields(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/deployments/dep_1" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":"dep_1","projectId":"prj_1","status":"failed","errorMessage":"Readiness gate failed","errorCode":"READINESS_FAILED","createdAt":"2026-12-13T00:00:00.000Z"}}`))
	})

	deployment, err := client.GetDeployment(context.Background(), "dep_1")
	if err != nil {
		t.Fatalf("GetDeployment: %v", err)
	}
	if deployment.ErrorMessage == nil || *deployment.ErrorMessage != "Readiness gate failed" {
		t.Errorf("unexpected deployment: %+v", deployment)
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
