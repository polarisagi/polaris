package plugin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/polarisagi/polaris/internal/protocol"
)

func TestPluginCatalogRejectsRemovedViews(t *testing.T) {
	h := &PluginHandler{}
	for _, view := range []string{"expert", "team"} {
		w := httptest.NewRecorder()
		h.HandleListPluginCatalog(w, httptest.NewRequest("GET", "/v1/plugins/catalog?view="+view, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("view=%s: got %d", view, w.Code)
		}
	}
}

func TestCachedCatalogDropsRetiredKinds(t *testing.T) {
	entry := protocol.RegistryEntry{Type: "plugin", BrowseKinds: []string{"expert", "team"}}
	if got := inferBrowseKinds(entry, "market"); len(got) != 0 {
		t.Fatalf("unexpected categories: %v", got)
	}
	entry.BrowseKinds = []string{"expert", "skill", "team"}
	if got := inferBrowseKinds(entry, "market"); len(got) != 1 || got[0] != "skill" {
		t.Fatalf("unexpected categories: %v", got)
	}
}

func TestCachedCatalogSkipsLegacyRolePaths(t *testing.T) {
	for _, dir := range []string{"experts", "teams", "plugins"} {
		entry := protocol.RegistryEntry{Type: "plugin", BrowseKinds: []string{"plugin"}, Entry: []byte(`{"source":{"path":"/market/` + dir + `/research"}}`)}
		got := inferBrowseKinds(entry, "polarisagi/polaris-official")
		if (len(got) > 0) != (dir == "plugins") {
			t.Fatalf("%s: unexpected categories %v", dir, got)
		}
	}
}
