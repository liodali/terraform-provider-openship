package provider

import (
	"encoding/json"
	"testing"
)

func mustRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return encoded
}

func entryMap(t *testing.T, raw json.RawMessage) []map[string]any {
	t.Helper()
	var entries []map[string]any
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("unmarshal set: %v", err)
	}
	return entries
}

// liveSet builds a stored route set the way the API returns one: port as a
// number, entries in stored order, foreign fields included.
func liveSet(t *testing.T, entries ...map[string]any) json.RawMessage {
	return mustRaw(t, entries)
}

func upsert(port int64, hostname string) map[string]any {
	return entryJSON(port, hostname)
}

func TestMergeEndpointSet(t *testing.T) {
	t.Run("empty live set: primary first, then secondaries sorted by port", func(t *testing.T) {
		set, changed, err := mergeEndpointSet(nil, nil, []map[string]any{
			upsert(3000, "app.example.com"),
			upsert(3211, "actions.example.com"),
			upsert(3210, "api.example.com"),
		})
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		if !changed {
			t.Fatalf("empty set + routes must count as changed")
		}
		entries := entryMap(t, set)
		if len(entries) != 3 {
			t.Fatalf("entries = %v", entries)
		}
		if port, _ := entryPort(entries[0]); port != 3000 {
			t.Errorf("first entry must be the primary (port 3000), got %v", entries[0])
		}
		if port, _ := entryPort(entries[1]); port != 3210 {
			t.Errorf("secondaries must be sorted by port, got %v", entries[1])
		}
	})

	t.Run("identical set is not changed (no write)", func(t *testing.T) {
		live := liveSet(t, map[string]any{"port": 3000, "domainType": "custom", "customDomain": "app.example.com"})
		set, changed, err := mergeEndpointSet(live, nil, []map[string]any{upsert(3000, "app.example.com")})
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		if changed {
			t.Errorf("semantically equal sets must not be rewritten (set=%s)", set)
		}
	})

	t.Run("primary hostname change replaces the primary entry only", func(t *testing.T) {
		live := liveSet(t,
			map[string]any{"port": 3000, "domainType": "custom", "customDomain": "old.example.com"},
			map[string]any{"port": 3211, "domainType": "custom", "customDomain": "actions.example.com", "note": "foreign extra field"},
		)
		set, changed, err := mergeEndpointSet(live, nil, []map[string]any{upsert(3000, "new.example.com")})
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		if !changed {
			t.Fatalf("hostname change must count as changed")
		}
		entries := entryMap(t, set)
		if entries[0]["customDomain"] != "new.example.com" {
			t.Errorf("primary = %v", entries[0])
		}
		// The foreign entry survives verbatim — including unknown fields.
		if entries[1]["customDomain"] != "actions.example.com" || entries[1]["note"] != "foreign extra field" {
			t.Errorf("foreign entry not preserved verbatim: %v", entries[1])
		}
	})

	t.Run("dropping a configured secondary removes its port from the set", func(t *testing.T) {
		live := liveSet(t,
			map[string]any{"port": 3000, "domainType": "custom", "customDomain": "app.example.com"},
			map[string]any{"port": 3211, "domainType": "custom", "customDomain": "actions.example.com"},
		)
		set, changed, err := mergeEndpointSet(live, map[int64]bool{3211: true}, []map[string]any{upsert(3000, "app.example.com")})
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		if !changed {
			t.Fatalf("removal must count as changed")
		}
		entries := entryMap(t, set)
		if len(entries) != 1 || entries[0]["port"] != float64(3000) {
			t.Errorf("set = %v; want only the primary", entries)
		}
	})

	t.Run("clearing the primary leaves foreign routes, primary first absent", func(t *testing.T) {
		live := liveSet(t,
			map[string]any{"port": 3000, "domainType": "custom", "customDomain": "app.example.com"},
			map[string]any{"port": 3211, "domainType": "custom", "customDomain": "actions.example.com"},
		)
		set, changed, err := mergeEndpointSet(live, map[int64]bool{3000: true}, nil)
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		if !changed {
			t.Fatalf("primary removal must count as changed")
		}
		entries := entryMap(t, set)
		if len(entries) != 1 || entries[0]["port"] != float64(3211) {
			t.Errorf("set = %v; want only the foreign 3211 route", entries)
		}
	})

	t.Run("clearing everything yields an empty array, not null", func(t *testing.T) {
		live := liveSet(t, map[string]any{"port": 3000, "domainType": "custom", "customDomain": "app.example.com"})
		set, changed, err := mergeEndpointSet(live, map[int64]bool{3000: true}, nil)
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		if !changed || string(set) != "[]" {
			t.Errorf("set = %s, changed = %v; want [] + changed", set, changed)
		}
	})

	t.Run("numeric-string ports in live entries are recognized as the set key", func(t *testing.T) {
		live := liveSet(t, map[string]any{"port": "3000", "domainType": "custom", "customDomain": "app.example.com"})
		set, changed, err := mergeEndpointSet(live, nil, []map[string]any{upsert(3000, "app.example.com")})
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		if changed {
			t.Errorf("same route with a string port must not differ: %s", set)
		}
	})
}
