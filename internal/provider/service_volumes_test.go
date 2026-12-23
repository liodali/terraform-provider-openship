package provider

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/liodali/terraform-provider-openship/internal/client"
)

func serviceModelWithVolumes(volumes ...string) *serviceResourceModel {
	model := serviceModelWith("", 0)
	if volumes == nil {
		model.Volumes = types.ListNull(types.StringType)
		return model
	}
	values := make([]types.String, 0, len(volumes))
	for _, volume := range volumes {
		values = append(values, types.StringValue(volume))
	}
	list, diagnostics := types.ListValueFrom(context.Background(), types.StringType, values)
	if diagnostics.HasError() {
		panic(fmt.Sprintf("test fixture: %s", diagnostics.Errors()))
	}
	model.Volumes = list
	return model
}

func TestVolumesProblem(t *testing.T) {
	for _, testCase := range []struct {
		mount       string
		wantProblem bool
	}{
		{mount: "data:/var/lib/mysql"},
		{mount: "data:/var/lib/mysql:ro"},
		// The shape live services use.
		{mount: "staging-provider-state:/app/provider-state"},
		// Host bind mounts are what the platform forbids.
		{mount: "/srv/mysql:/var/lib/mysql", wantProblem: true},
		// A relative source only means something for a repository build.
		{mount: "./data:/data", wantProblem: true},
		// Not a mount at all.
		{mount: "data", wantProblem: true},
		{mount: "data:var/lib", wantProblem: true},
		{mount: ":/var/lib/mysql", wantProblem: true},
	} {
		t.Run(testCase.mount, func(t *testing.T) {
			problem := volumeProblem(testCase.mount)
			if testCase.wantProblem && problem == "" {
				t.Fatalf("want a problem for %q", testCase.mount)
			}
			if !testCase.wantProblem && problem != "" {
				t.Fatalf("want no problem for %q, got %q", testCase.mount, problem)
			}
			if testCase.wantProblem && !strings.Contains(problem, "name:/container/path") {
				t.Errorf("the problem should show the expected form: %q", problem)
			}
		})
	}
}

func TestServiceRequestBodyVolumes(t *testing.T) {
	body := serviceRequestBody(serviceModelWithVolumes())
	if body.Volumes != nil {
		t.Errorf("volumes = %v without any configured, want none", body.Volumes)
	}

	body = serviceRequestBody(serviceModelWithVolumes("data:/var/lib/mysql", "logs:/var/log:ro"))
	if len(body.Volumes) != 2 || body.Volumes[0] != "data:/var/lib/mysql" || body.Volumes[1] != "logs:/var/log:ro" {
		t.Errorf("volumes = %v, want the configured mounts in order", body.Volumes)
	}
}

// volumesProblem reads the model, not a single string: the first bad mount
// is reported, and a configuration with no volumes raises nothing.
func TestVolumesProblemReadsTheModel(t *testing.T) {
	if problem := volumesProblem(serviceModelWithVolumes()); problem != "" {
		t.Errorf("no volumes, got %q", problem)
	}
	if problem := volumesProblem(serviceModelWithVolumes("data:/var/lib/mysql", "/etc:/etc", "./x:/x")); problem == "" || !strings.Contains(problem, "/etc:/etc") {
		t.Errorf("want the first bad mount reported, got %q", problem)
	}
}

func text(value string) *string { return &value }

func stringList(t *testing.T, values ...string) types.List {
	t.Helper()
	elements := make([]types.String, 0, len(values))
	for _, value := range values {
		elements = append(elements, types.StringValue(value))
	}
	list, diagnostics := types.ListValueFrom(context.Background(), types.StringType, elements)
	if diagnostics.HasError() {
		t.Fatalf("test fixture: %s", diagnostics.Errors())
	}
	return list
}

// The platform's report is authoritative. When it says a list the
// configuration asked for is empty, the state has to say so too: OpenTofu
// then fails the apply or shows the difference on the next plan. Keeping the
// configured value instead once hid a write the platform had not kept.
func TestApplyServiceReportsWhatThePlatformHas(t *testing.T) {
	model := serviceModelWithVolumes("mysql-data:/var/lib/mysql")
	model.Ports = stringList(t, "18000:8000")
	model.CommandArgv = stringList(t, "mysqld")
	service := &client.Service{
		ID: "svc_1", ProjectID: "prj_1", Name: "db", Image: text("mysql:8.4"),
		Ports:       []*string{text("18000:8000")},
		CommandArgv: []*string{text("mysqld")},
		// The platform did not keep the configured volume.
	}

	applyService(model, service)

	if model.Volumes.IsNull() {
		t.Fatalf("volumes = null, want an empty list: a resource that had a list keeps having one")
	}
	if elements := model.Volumes.Elements(); len(elements) != 0 {
		t.Fatalf("volumes = %v, want empty: the state must show what the platform has, not what was asked for", elements)
	}
	if elements := model.Ports.Elements(); len(elements) != 1 {
		t.Errorf("ports = %v, want the one the platform reports", elements)
	}

	// What the platform does report is mirrored.
	service.Volumes = []*string{text("mysql-data:/var/lib/mysql")}
	applyService(model, service)
	if elements := model.Volumes.Elements(); len(elements) != 1 {
		t.Errorf("volumes = %v, want the reported mount", elements)
	}

	// A resource that never had a list does not gain an empty one (a fresh
	// import of a service without volumes).
	fresh := serviceModelWithVolumes()
	service.Volumes = nil
	applyService(fresh, service)
	if !fresh.Volumes.IsNull() {
		t.Errorf("volumes = %v, want null for a resource that never had a list", fresh.Volumes)
	}
}

// The convergence check after a rollout: it names exactly the fields the
// configuration sets whose value the platform reports differently.
func TestOwnedFieldsDiffer(t *testing.T) {
	intended := serviceModelWithVolumes("symfony-mysql-data:/var/lib/mysql")
	intended.Image = types.StringValue("mysql:8.4")
	intended.Ports = stringList(t, "18000:8000")
	intended.CommandArgv = stringList(t, "mysqld", "--innodb-buffer-pool-size=64M")

	same := serviceModelWithVolumes("symfony-mysql-data:/var/lib/mysql")
	same.Image = types.StringValue("mysql:8.4")
	same.Ports = stringList(t, "18000:8000")
	same.CommandArgv = stringList(t, "mysqld", "--innodb-buffer-pool-size=64M")
	if differences := ownedFieldsDiffer(same, intended); len(differences) != 0 {
		t.Fatalf("identical values reported as different: %v", differences)
	}

	// A sibling's rollout replayed the older volume name and an older image.
	replayed := serviceModelWithVolumes("mysql-data:/var/lib/mysql")
	replayed.Image = types.StringValue("mysql:8.0")
	replayed.Ports = stringList(t, "18000:8000")
	replayed.CommandArgv = stringList(t, "mysqld", "--innodb-buffer-pool-size=64M")
	differences := ownedFieldsDiffer(replayed, intended)
	if strings.Join(differences, ",") != "image,volumes" {
		t.Errorf("differences = %v, want [image volumes]", differences)
	}

	// A field the configuration does not set is never a difference, however
	// the platform holds it: it is someone else's.
	unsetCommand := serviceModelWithVolumes("symfony-mysql-data:/var/lib/mysql")
	unsetCommand.Image = types.StringValue("mysql:8.4")
	unsetCommand.Ports = stringList(t, "18000:8000")
	unsetCommand.CommandArgv = stringList(t, "mysqld", "--innodb-buffer-pool-size=64M")
	unsetCommand.Command = types.StringValue("something set in the dashboard")
	if differences := ownedFieldsDiffer(unsetCommand, intended); len(differences) != 0 {
		t.Errorf("a command the configuration leaves unset must not count: %v", differences)
	}
}
