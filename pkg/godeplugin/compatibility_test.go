package godeplugin

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// This golden contract is replayed on both sides, including Go 1.24.
// Each row must be meaningful even if the other checkout is unavailable.
func TestPluginCompatibilityMatrix(t *testing.T) {
	raw, err := os.ReadFile("testdata/compatibility.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Protocol int
		Native   []string
		Full     []string
		Rows     []struct {
			Name                 string
			Manifest             Manifest
			Profile              *CapabilityProfile
			Legacy, Native, Full string
		}
	}
	if err = json.Unmarshal(raw, &fixture); err != nil || fixture.Protocol != ProtocolVersion || len(fixture.Rows) < 5 {
		t.Fatal(err)
	}
	for _, row := range fixture.Rows {
		t.Run(row.Name, func(t *testing.T) {
			p := row.Manifest.CapabilityProfile()
			if !reflect.DeepEqual(p, row.Profile) {
				got, _ := json.Marshal(p)
				t.Fatalf("unexpected capability profile %s", got)
			}
			for _, env := range []struct {
				caps []string
				want string
			}{{nil, row.Legacy}, {fixture.Native, row.Native}, {fixture.Full, row.Full}} {
				if got := p.Compatibility(env.caps); got != env.want {
					t.Fatalf("host=%v, got %q want %q", env.caps, got, env.want)
				}
			}
		})
	}
}
