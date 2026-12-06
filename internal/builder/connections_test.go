package builder

import (
	"reflect"
	"slices"
	"testing"

	pgpilotv1 "github.com/jamalshahverdiev/pgpilot-operator/api/v1"
)

func limited(monitor *pgpilotv1.PgpilotMonitor, limit int32) *pgpilotv1.PgpilotMonitor {
	monitor.Spec.Connections = &pgpilotv1.ConnectionsSpec{MaxPerDatabase: &limit}
	return monitor
}

// The limit of sessions in a database is an option of pgwatch on the command
// line, and only there where the monitor sets one: an argument more on every
// collector would replace the pod of every monitor at the upgrade.
func TestBuildArgs_MaxConnectionsPerDatabase(t *testing.T) {
	merged := MergedMetrics{Preset: "basic"}
	const option = "--max-parallel-connections-per-db"
	has := func(args []string) []string {
		var found []string
		for _, arg := range args {
			if len(arg) >= len(option) && arg[:len(option)] == option {
				found = append(found, arg)
			}
		}
		return found
	}

	if found := has(buildArgs(newTestMonitor(), merged)); len(found) != 0 {
		t.Errorf("a monitor that sets no limit is started with %v", found)
	}
	empty := newTestMonitor()
	empty.Spec.Connections = &pgpilotv1.ConnectionsSpec{}
	if !reflect.DeepEqual(buildArgs(empty, merged), buildArgs(newTestMonitor(), merged)) {
		t.Error("an empty connections block changes the arguments of the collector")
	}
	if MaxConnectionsPerDatabase(empty) != 0 || MaxConnectionsPerDatabase(newTestMonitor()) != 0 {
		t.Error("a limit where none is set")
	}

	for _, monitor := range []*pgpilotv1.PgpilotMonitor{limited(newTestMonitor(), 2), limited(withDatabases(newTestMonitor()), 2)} {
		args := buildArgs(monitor, merged)
		if found := has(args); !slices.Equal(found, []string{option + "=2"}) {
			t.Errorf("a limit of 2 is passed as %v, in %v", found, args)
		}
	}

	// The limit is no part of the configuration pgwatch reads from its
	// files: the hash stays, the pod template changes.
	_, plain, err := BuildConfigMap(newTestMonitor(), merged)
	if err != nil {
		t.Fatal(err)
	}
	_, withLimit, err := BuildConfigMap(limited(newTestMonitor(), 3), merged)
	if err != nil {
		t.Fatal(err)
	}
	if plain != withLimit {
		t.Error("the limit changes the hash of the configuration")
	}
	versions := PodTemplateVersions{Config: plain}
	if reflect.DeepEqual(BuildDeployment(newTestMonitor(), merged, versions).Spec.Template,
		BuildDeployment(limited(newTestMonitor(), 3), merged, versions).Spec.Template) {
		t.Error("the limit leaves the pod template as it was: the collector would not be replaced")
	}
}
