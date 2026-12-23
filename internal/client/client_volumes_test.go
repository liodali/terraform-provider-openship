package client

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

// Clearing a list on update depends on an empty list reaching the API. An
// ordinary slice with omitempty drops it, so for a long time "send [] to
// clear" documented behaviour that never happened.
func TestUpdateServiceEmptyListIsSentNotOmitted(t *testing.T) {
	encoded, err := json.Marshal(UpdateServiceBody{
		Ports:   StringListOf(nil),
		Volumes: StringListOf([]string{}),
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, field := range []string{"ports", "volumes"} {
		raw, present := body[field]
		if !present {
			t.Errorf("%s must be present to clear it, got %s", field, encoded)
			continue
		}
		if string(raw) != "[]" {
			t.Errorf("%s = %s, want []", field, raw)
		}
	}

	// A list the configuration does not set stays absent, which on this
	// endpoint means "keep what is stored".
	encoded, err = json.Marshal(UpdateServiceBody{Name: func() *string { s := "api"; return &s }()})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// A fresh map: unmarshalling into the one above would keep its keys.
	body = map[string]json.RawMessage{}
	if err := json.Unmarshal(encoded, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, field := range []string{"ports", "commandArgv", "volumes"} {
		if _, present := body[field]; present {
			t.Errorf("%s must be absent when not set, got %s", field, encoded)
		}
	}
}

func TestServiceVolumesContract(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/projects/prj_1/services" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body struct {
			Volumes []string `json:"volumes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		// Shape in use on live instances: a named volume and a container path.
		if len(body.Volumes) != 1 || body.Volumes[0] != "data:/var/lib/mysql" {
			t.Errorf("volumes = %v, want [data:/var/lib/mysql]", body.Volumes)
		}
		_, _ = w.Write([]byte(`{"service":{"id":"svc_1","projectId":"prj_1","kind":"compose","name":"db","image":"mysql:8.4","environment":{},"volumes":["data:/var/lib/mysql"],"namespaceVolumes":true,"enabled":true}}`))
	})

	created, err := client.CreateService(context.Background(), "prj_1", CreateServiceBody{
		Name: "db", Image: "mysql:8.4", Volumes: []string{"data:/var/lib/mysql"},
	})
	if err != nil {
		t.Fatalf("CreateService: %v", err)
	}
	if len(created.Volumes) != 1 || *created.Volumes[0] != "data:/var/lib/mysql" {
		t.Errorf("volumes not read back: %+v", created.Volumes)
	}
}
