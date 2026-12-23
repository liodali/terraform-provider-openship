package provider

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/liodali/terraform-provider-openship/internal/client"
)

func serviceModelWith(domain string, port int64) *serviceResourceModel {
	model := &serviceResourceModel{
		CustomDomain: types.StringNull(),
		ExposedPort:  types.Int64Null(),
	}
	if domain != "" {
		model.CustomDomain = types.StringValue(domain)
		model.ExposedPort = types.Int64Value(port)
	}
	return model
}

func apiServiceWith(domain, port string, exposed bool) *client.Service {
	service := &client.Service{Exposed: exposed}
	if domain != "" {
		service.CustomDomain = &domain
	}
	if port != "" {
		service.ExposedPort = &port
	}
	return service
}

// routingJSON renders just the routing fields of a patch, as they go on the wire.
func routingJSON(t *testing.T, patch client.UpdateServiceBody) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(client.UpdateServiceBody{
		Exposed:         patch.Exposed,
		DomainType:      patch.DomainType,
		CustomDomain:    patch.CustomDomain,
		ExposedPort:     patch.ExposedPort,
		PublicEndpoints: patch.PublicEndpoints,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return body
}

func TestRoutingConfigured(t *testing.T) {
	domainOnly := serviceModelWith("", 0)
	domainOnly.CustomDomain = types.StringValue("weather.example.com")
	portOnly := serviceModelWith("", 0)
	portOnly.ExposedPort = types.Int64Value(8000)

	for _, testCase := range []struct {
		name  string
		model *serviceResourceModel
		want  bool
	}{
		{"neither set", serviceModelWith("", 0), true},
		{"both set", serviceModelWith("weather.example.com", 8000), true},
		{"domain without port", domainOnly, false},
		{"port without domain", portOnly, false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := routingConfigured(testCase.model); got != testCase.want {
				t.Errorf("routingConfigured = %v, want %v", got, testCase.want)
			}
		})
	}
}

// The ownership rule, one case per line: only the domain the configuration
// declares is ever written or cleared. A nil `want` means nothing at all may
// be written — not even fields that would leave the platform unchanged.
func TestRoutingPatch(t *testing.T) {
	set := map[string]any{
		"exposed": true, "domainType": "custom", "customDomain": "weather.example.com", "exposedPort": "8000",
	}
	for _, testCase := range []struct {
		name     string
		plan     *serviceResourceModel
		current  any
		mayClear bool
		want     map[string]any
	}{
		{
			name:    "nothing configured, nothing recorded",
			plan:    serviceModelWith("", 0),
			current: serviceModelWith("", 0), mayClear: true,
		},
		{
			name: "a dashboard-owned domain is never cleared on adoption",
			plan: serviceModelWith("", 0),
			// The service row carries a domain, but an adopted row is not
			// prior state: nothing proves it is this configuration's to remove.
			current:  apiServiceWith("dash.example.com", "80", true),
			mayClear: false,
		},
		{
			name: "adoption never clears a recorded domain",
			plan: serviceModelWith("", 0),
			// An adopted row with a domain this configuration no longer has.
			current: apiServiceWith("old.example.com", "80", true), mayClear: false,
		},
		{
			name: "unchanged against prior state",
			plan: serviceModelWith("weather.example.com", 8000),
			// Exactly the same routing already in state.
			current: serviceModelWith("weather.example.com", 8000), mayClear: true,
		},
		{
			name: "unchanged against the API row",
			plan: serviceModelWith("weather.example.com", 8000),
			// An adopted row that already carries the configured domain.
			current: apiServiceWith("weather.example.com", "8000", true), mayClear: false,
		},
		{
			name:    "domain added",
			plan:    serviceModelWith("weather.example.com", 8000),
			current: serviceModelWith("", 0), mayClear: true,
			want: set,
		},
		{
			name:    "adopted row lacks the configured domain",
			plan:    serviceModelWith("weather.example.com", 8000),
			current: apiServiceWith("", "", false), mayClear: false,
			want: set,
		},
		{
			name: "port changed",
			plan: serviceModelWith("weather.example.com", 8080),
			// Same hostname, previously routed to another port.
			current: serviceModelWith("weather.example.com", 8000), mayClear: true,
			want: map[string]any{
				"exposed": true, "domainType": "custom", "customDomain": "weather.example.com", "exposedPort": "8080",
			},
		},
		{
			name: "hostname changed",
			plan: serviceModelWith("new.example.com", 8000),
			// The old hostname is released by the same write.
			current: serviceModelWith("old.example.com", 8000), mayClear: true,
			want: map[string]any{
				"exposed": true, "domainType": "custom", "customDomain": "new.example.com", "exposedPort": "8000",
			},
		},
		{
			name: "domain removed",
			plan: serviceModelWith("", 0),
			// Prior state proves this configuration owned it. The route
			// set that actually removes the route is attached by Update
			// from the live row (see remainingRoutesJSON); the scalar part
			// closes the exposure and releases the hostname.
			current: serviceModelWith("weather.example.com", 8000), mayClear: true,
			want: map[string]any{"exposed": false, "customDomain": nil},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			patch, needed := routingPatch(testCase.plan, testCase.current, testCase.mayClear)
			got := routingJSON(t, patch)
			if testCase.want == nil {
				if needed || len(got) != 0 {
					t.Fatalf("want no routing write, got needed=%v routing=%v", needed, got)
				}
				return
			}
			if !needed {
				t.Fatalf("want a routing write, got none")
			}
			if !reflect.DeepEqual(got, testCase.want) {
				t.Errorf("routing = %v, want %v", got, testCase.want)
			}
		})
	}
}

// TestRemainingRoutesJSON covers the clear-side route set: the provider's
// route (the one on the port it published for its domain) goes, routes
// configured elsewhere stay, and an empty set comes back as [] — the
// internal-only service.
func TestRemainingRoutesJSON(t *testing.T) {
	live := func(set string) *client.Service {
		return &client.Service{PublicEndpoints: json.RawMessage(set)}
	}

	got, err := remainingRoutesJSON(live(`[]`), nil)
	if err != nil || string(got) != "[]" {
		t.Errorf("empty set: remaining = %s, err = %v; want []", got, err)
	}
	got, err = remainingRoutesJSON(&client.Service{}, strPtr("80"))
	if err != nil || string(got) != "[]" {
		t.Errorf("no set at all: remaining = %s, err = %v; want []", got, err)
	}

	// The ordinary case: the provider's route is the only one.
	got, err = remainingRoutesJSON(live(`[{"port":80,"domainType":"custom","customDomain":"weather.example.com"}]`), strPtr("80"))
	if err != nil || string(got) != "[]" {
		t.Errorf("only the provider's route: remaining = %s, err = %v; want []", got, err)
	}

	// A route on another port survives verbatim — it belongs to someone
	// else. The set stores the port as a number.
	got, err = remainingRoutesJSON(live(`[
		{"port":80,"domainType":"custom","customDomain":"weather.example.com"},
		{"port":8080,"domainType":"custom","customDomain":"admin.example.com"}
	]`), strPtr("80"))
	if err != nil {
		t.Fatalf("survivor: %v", err)
	}
	var routes []map[string]any
	if err := json.Unmarshal(got, &routes); err != nil {
		t.Fatalf("remaining is not a list: %v (%s)", err, got)
	}
	if len(routes) != 1 || routes[0]["customDomain"] != "admin.example.com" {
		t.Errorf("remaining = %s; want only the foreign route on 8080", got)
	}

	// A string form of the port matches the number form.
	got, err = remainingRoutesJSON(live(`[{"port":"80"},{"port":81}]`), strPtr("80"))
	if err != nil {
		t.Fatalf("string port: %v", err)
	}
	if err := json.Unmarshal(got, &routes); err != nil || len(routes) != 1 || routes[0]["port"] != float64(81) {
		t.Errorf("remaining = %s; want only port 81", got)
	}

	// A malformed set is an error, not a silent wipe.
	if _, err := remainingRoutesJSON(live(`{"not":"a list"}`), strPtr("80")); err == nil {
		t.Errorf("a malformed route set must be reported, not wiped")
	}
}

func strPtr(value string) *string { return &value }

func TestServiceRequestBodyRouting(t *testing.T) {
	body := serviceRequestBody(serviceModelWith("", 0))
	if body.Exposed || body.DomainType != "" || body.CustomDomain != nil || body.ExposedPort != nil {
		t.Errorf("without a domain nothing is routed: %+v", body)
	}

	body = serviceRequestBody(serviceModelWith("weather.example.com", 8000))
	if !body.Exposed || body.DomainType != "custom" {
		t.Errorf("a domain must be exposed as custom: %+v", body)
	}
	if body.CustomDomain == nil || *body.CustomDomain != "weather.example.com" {
		t.Errorf("customDomain = %v", body.CustomDomain)
	}
	if body.ExposedPort == nil || *body.ExposedPort != "8000" {
		t.Errorf("exposedPort = %v, want the string \"8000\" the API stores", body.ExposedPort)
	}
}

func TestFailureLines(t *testing.T) {
	failed := `Deploy failed: "api" never answered at 127.0.0.1:18000/ within 180s (or answered 500+).`
	entries := []client.DeploymentLogEntry{
		{Message: "Creating service container openship-x-api from img@sha256:abc..."},
		{Message: "Waiting for \"api\" to answer at 127.0.0.1:18000/ (1s elapsed)…"},
		// The platform colours some lines and repeats others; a repeated
		// line may differ only in its colour codes.
		{Message: "\x1b[1;31m" + failed + "\x1b[0m"},
		{Message: `Service "api" failed: "api" never answered at 127.0.0.1:18000/ within 180s (or answered 500+).`},
		{Message: "\x1b[1;31m" + failed},
		{Message: "Deployment completed with warnings: 1/3 services failed: api"},
	}

	want := []string{
		failed,
		`Service "api" failed: "api" never answered at 127.0.0.1:18000/ within 180s (or answered 500+).`,
		"Deployment completed with warnings: 1/3 services failed: api",
	}
	if got := failureLines(entries); !reflect.DeepEqual(got, want) {
		t.Errorf("failureLines =\n%q\nwant\n%q", got, want)
	}

	// A long rollout must not bury the summary that follows: only the last
	// few failures are kept…
	many := make([]client.DeploymentLogEntry, 0, 10)
	for i := 0; i < 10; i++ {
		many = append(many, client.DeploymentLogEntry{Message: fmt.Sprintf("step %d failed", i)})
	}
	got := failureLines(many)
	if len(got) != 6 || got[0] != "step 4 failed" || got[5] != "step 9 failed" {
		t.Errorf("want the last 6 of 10 failures, got %q", got)
	}

	// …and none of them may be a whole page of output.
	got = failureLines([]client.DeploymentLogEntry{{Message: "error: " + strings.Repeat("x", 500)}})
	if len(got) != 1 || len([]rune(got[0])) != 401 || !strings.HasSuffix(got[0], "…") {
		t.Errorf("want one line cut to 400 runes plus an ellipsis, got %d chars", len([]rune(strings.Join(got, ""))))
	}
}
