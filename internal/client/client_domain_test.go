package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// These fixtures pin the parts of the wire contract a custom domain relies
// on. The payloads are copied from live responses: the domain routes wrap a
// list in { data: … } but answer a single read and a verify as a bare record.

func TestCreateServiceSendsRoutingOnlyWithDomain(t *testing.T) {
	without, err := json.Marshal(CreateServiceBody{Name: "api", Image: "img"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(without, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body["exposed"] != false {
		t.Errorf("exposed = %v without a domain, want false", body["exposed"])
	}
	for _, key := range []string{"domainType", "customDomain", "exposedPort"} {
		if _, exists := body[key]; exists {
			t.Errorf("%s must be omitted without a domain: %v", key, body)
		}
	}

	domain, port := "weather.example.com", "8000"
	with, err := json.Marshal(CreateServiceBody{
		Name: "api", Image: "img",
		Exposed: true, DomainType: "custom", CustomDomain: &domain, ExposedPort: &port,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body = map[string]any{}
	if err := json.Unmarshal(with, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for key, want := range map[string]any{
		"exposed": true, "domainType": "custom", "customDomain": domain, "exposedPort": port,
	} {
		if body[key] != want {
			t.Errorf("%s = %v, want %v", key, body[key], want)
		}
	}
}

func TestUpdateServiceRoutingCanSayClear(t *testing.T) {
	// On PATCH, absent means "keep" and null means "clear". An ordinary
	// pointer with omitempty cannot express the second one.
	encoded, err := json.Marshal(UpdateServiceBody{
		Name:         func() *string { s := "api"; return &s }(),
		Exposed:      json.RawMessage(`false`),
		DomainType:   json.RawMessage(`"free"`),
		CustomDomain: json.RawMessage(`null`),
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	value, present := body["customDomain"]
	if !present || value != nil {
		t.Errorf("customDomain must be present and null to clear it, got present=%v value=%v", present, value)
	}
	if body["exposed"] != false || body["domainType"] != "free" {
		t.Errorf("unexpected routing: exposed=%v domainType=%v", body["exposed"], body["domainType"])
	}
	if _, exists := body["exposedPort"]; exists {
		t.Errorf("an empty RawMessage must be omitted: %v", body)
	}
}

func TestListProjectDomainsContract(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/domains" || r.URL.Query().Get("projectId") != "prj_1" {
			t.Errorf("unexpected %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		if got := r.Header.Get("X-Organization-Id"); got != "org_123" {
			t.Errorf("X-Organization-Id = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"dom_1","ownerType":"project","projectId":"prj_1","serviceId":"svc_1","webhookSourceId":null,"hostname":"weather.example.com","targetPort":8000,"targetPath":null,"domainType":"custom","isPrimary":false,"redirectTo":null,"redirectStatus":null,"externalIngress":false,"manualSsl":false,"status":"active","verificationToken":null,"verified":true,"verifiedAt":"2026-12-22T23:10:36.384Z","verifyAttempts":0,"lastVerifyError":null,"lastCheckedAt":null,"sslStatus":"active","sslIssuer":"YE1","sslExpiresAt":"2027-03-22T22:12:02.000Z","createdAt":"2026-12-22T23:09:54.000Z","updatedAt":"2026-12-22T23:10:36.384Z"}]}`))
	})

	domains, err := client.ListProjectDomains(context.Background(), "prj_1")
	if err != nil {
		t.Fatalf("ListProjectDomains: %v", err)
	}
	if len(domains) != 1 {
		t.Fatalf("got %d domains, want 1", len(domains))
	}
	domain := domains[0]
	if domain.ID != "dom_1" || domain.Hostname != "weather.example.com" || domain.Status != "active" {
		t.Errorf("unexpected domain: %+v", domain)
	}
	if !domain.Verified || domain.SSLStatus != "active" {
		t.Errorf("expected an active domain: %+v", domain)
	}
	if domain.ServiceID == nil || *domain.ServiceID != "svc_1" {
		t.Errorf("serviceId = %v, want svc_1", domain.ServiceID)
	}
	if domain.SSLIssuer == nil || *domain.SSLIssuer != "YE1" || domain.SSLExpiresAt == nil {
		t.Errorf("certificate fields not read: %+v", domain)
	}
}

func TestVerifyDomainContract(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/domains/dom_1/verify" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		// A bare record: there is no { data: … } wrapper here.
		_, _ = w.Write([]byte(`{"verified":true,"cnameVerified":true,"txtVerified":true,"recordVerified":true,"message":"Domain verified — certificate issued.","sslStatus":"active"}`))
	})

	result, err := client.VerifyDomain(context.Background(), "dom_1")
	if err != nil {
		t.Fatalf("VerifyDomain: %v", err)
	}
	if !result.Verified || result.SSLStatus != "active" || !strings.Contains(result.Message, "certificate issued") {
		t.Errorf("unexpected verification result: %+v", result)
	}
}

func TestVerifyDomainRefusalCarriesStatusAndReason(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"error":"DNS for weather.example.com does not point at this server"}`))
	})

	_, err := client.VerifyDomain(context.Background(), "dom_1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %v", err)
	}
	// The provider distinguishes a refusal (ask again later, by the user) from
	// an unknown outcome (keep watching), so the status must survive.
	if apiErr.Status != http.StatusUnprocessableEntity {
		t.Errorf("status = %d, want 422", apiErr.Status)
	}
	if !strings.Contains(apiErr.Message, "does not point at this server") {
		t.Errorf("message = %q, want the platform's reason", apiErr.Message)
	}
}

func TestGetDeploymentLogContract(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		tail    int
		wantURL string
	}{
		{name: "bounded to the last lines", tail: 300, wantURL: "/api/deployments/dep_1/logs?tail=300"},
		{name: "server default", tail: 0, wantURL: "/api/deployments/dep_1/logs"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != testCase.wantURL {
					t.Errorf("unexpected %s %s, want %s", r.Method, r.URL.RequestURI(), testCase.wantURL)
				}
				_, _ = w.Write([]byte(`{"data":[{"level":"info","message":"Service api started (abc) at 10.89.22.4.","timestamp":"2026-12-22T21:22:19.000Z"},{"level":"error","message":"\u001b[1;31mDeploy failed: \"api\" never answered at 127.0.0.1:18000/ within 180s","timestamp":"2026-12-22T21:25:31.000Z"}]}`))
			})

			entries, err := client.GetDeploymentLog(context.Background(), "dep_1", testCase.tail)
			if err != nil {
				t.Fatalf("GetDeploymentLog: %v", err)
			}
			if len(entries) != 2 || entries[1].Level != "error" || !strings.Contains(entries[1].Message, "never answered") {
				t.Errorf("unexpected log: %+v", entries)
			}
		})
	}
}
