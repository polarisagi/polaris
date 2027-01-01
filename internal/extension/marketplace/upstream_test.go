package marketplace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/polarisagi/polaris/internal/protocol"
)

func TestRealUpstreams(t *testing.T) {
	root := os.Getenv("POLARIS_CATALOG_ROOT")
	if root == "" {
		t.Skip("set POLARIS_CATALOG_ROOT")
	}
	raw, err := os.ReadFile(filepath.Join(root, "catalog", "upstreams.json"))
	if err != nil {
		t.Fatal(err)
	}
	rows, bad, err := parseUpstreams(raw)
	if err != nil {
		t.Fatal(err)
	}
	local, err := pluginEntries(protocol.Marketplace{ID: officialID}, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyBindings(root, append(local, rows...)); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, r := range local {
		ids[r.ID] = true
	}
	counts := map[string]int{}
	conflicts := 0
	for _, r := range rows {
		var e upstreamEntry
		if err := json.Unmarshal(r.Upstream, &e); err != nil {
			t.Fatal(err)
		}
		k := e.Source.Type
		for _, s := range e.Source.MCPServers {
			k = s.Type
		}
		counts[r.Type+"/"+k]++
		if ids[r.ID] {
			conflicts++
			t.Log("conflict", r.ID)
		}
	}
	t.Log("local", len(local), "accepted", len(rows), counts, "conflicts", conflicts, "rejected", bad)
	if len(bad) > 0 || conflicts != 0 {
		t.Fail()
	}
}
