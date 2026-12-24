/**
 * Additional public routes ("multi-route services"): one service serving
 * several hostnames, one per container port. The platform stores them as an
 * ORDERED set on the service row — entry [0] is the primary and its values
 * project over the scalar routing columns — keyed by port, merged per entry.
 *
 * The provider owns the routes it has configured (matched by port across
 * applies) and must never disturb routes configured elsewhere: foreign
 * entries are preserved verbatim. Primary-first ordering is mandatory here —
 * sending a set whose first entry is a secondary would project that
 * secondary onto the scalar columns (the exact "collapse" class of bug the
 * platform code documents).
 */

package provider

import (
	"encoding/json"
	"fmt"
	"sort"
)

// endpointEntry is the routing-relevant projection of one stored route. Any
// other fields a foreign entry carries are preserved verbatim but never
// compared — they are not ours to manage.
type endpointEntry struct {
	Port         int64
	DomainType   string
	Domain       string
	CustomDomain string
}

// publicEndpointConfig is one configured additional route.
type publicEndpointConfig struct {
	Port         int64
	CustomDomain string
}

func parseEndpointSet(raw json.RawMessage) ([]map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var entries []map[string]any
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("the service's route set is malformed: %w", err)
	}
	return entries, nil
}

// entryPort reads the set's key — the platform stores numbers, but tolerate
// numeric strings the way the API accepts them on writes, and the in-memory
// shapes the merge itself builds (int64/int).
func entryPort(entry map[string]any) (int64, bool) {
	switch value := entry["port"].(type) {
	case float64:
		return int64(value), true
	case int64:
		return value, true
	case int:
		return int64(value), true
	case string:
		var port int64
		if _, err := fmt.Sscanf(value, "%d", &port); err == nil {
			return port, true
		}
	}
	return 0, false
}

// canonicalEntry marshals the routing-relevant projection of an entry with
// sorted keys, so sets compare semantically regardless of map order.
func canonicalEntry(entry map[string]any) string {
	port, _ := entryPort(entry)
	projection := struct {
		CustomDomain string `json:"customDomain,omitempty"`
		Domain       string `json:"domain,omitempty"`
		DomainType   string `json:"domainType,omitempty"`
		Port         int64  `json:"port,omitempty"`
	}{
		CustomDomain: stringField(entry, "customDomain"),
		Domain:       stringField(entry, "domain"),
		DomainType:   stringField(entry, "domainType"),
		Port:         port,
	}
	encoded, err := json.Marshal(projection)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func stringField(entry map[string]any, key string) string {
	value, _ := entry[key].(string)
	return value
}

// entryJSON builds a stored-shape entry for a configured custom-domain route.
func entryJSON(port int64, hostname string) map[string]any {
	return map[string]any{
		"port":         port,
		"domainType":   "custom",
		"customDomain": hostname,
	}
}

// mergeEndpointSet merges configured routes into the service's live route set.
//
//   - upserts replace same-port entries (the platform keys the set by port).
//     The FIRST upsert is the primary route and is written first: its values
//     project over the scalar routing columns. Every other entry — secondary
//     upserts and preserved foreign routes alike — is then sorted by port,
//     so the set is deterministic regardless of configuration or storage
//     order;
//   - live entries whose port is in removePorts are dropped (routes this
//     configuration used to own and no longer sets, or a replaced primary);
//   - every other live entry is preserved verbatim (configured elsewhere).
//
// Returns the set to write (JSON array, never nil) and whether it differs
// semantically from the live set — no write is needed when it does not.
func mergeEndpointSet(
	liveRaw json.RawMessage,
	removePorts map[int64]bool,
	upserts []map[string]any,
) (json.RawMessage, bool, error) {
	live, err := parseEndpointSet(liveRaw)
	if err != nil {
		return nil, false, err
	}

	liveCanonical := make([]string, 0, len(live))
	for _, entry := range live {
		liveCanonical = append(liveCanonical, canonicalEntry(entry))
	}

	// Split live into kept (verbatim) and removed, then place upserts.
	kept := make([]map[string]any, 0, len(live))
	for _, entry := range live {
		port, ok := entryPort(entry)
		if ok && removePorts[port] {
			continue
		}
		kept = append(kept, entry)
	}

	// The FIRST upsert is the primary route and stays first (its values
	// project over the scalar columns). Every other entry — secondary
	// upserts and kept foreign routes alike — is sorted by port, so the set
	// is deterministic regardless of configuration or storage order.
	byUpsetPort := make(map[int64]bool, len(upserts))
	var primary map[string]any
	secondaryUpserts := make([]map[string]any, 0, len(upserts))
	for i, upsert := range upserts {
		port, _ := entryPort(upsert)
		byUpsetPort[port] = true
		if i == 0 {
			primary = upsert
			continue
		}
		secondaryUpserts = append(secondaryUpserts, upsert)
	}
	kept = filterPorts(kept, byUpsetPort) // an upserted port replaces its entry

	others := append(append([]map[string]any{}, secondaryUpserts...), kept...)
	sort.SliceStable(others, func(i, j int) bool {
		pi, _ := entryPort(others[i])
		pj, _ := entryPort(others[j])
		return pi < pj
	})

	final := make([]map[string]any, 0, 1+len(others))
	if primary != nil {
		final = append(final, primary)
	}
	final = append(final, others...)

	finalCanonical := make([]string, 0, len(final))
	for _, entry := range final {
		finalCanonical = append(finalCanonical, canonicalEntry(entry))
	}

	changed := !equalStringSlices(liveCanonical, finalCanonical)
	encoded, err := json.Marshal(final)
	if err != nil {
		return nil, false, err
	}
	return encoded, changed, nil
}

func filterPorts(entries []map[string]any, remove map[int64]bool) []map[string]any {
	kept := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		port, ok := entryPort(entry)
		if ok && remove[port] {
			continue
		}
		kept = append(kept, entry)
	}
	return kept
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
