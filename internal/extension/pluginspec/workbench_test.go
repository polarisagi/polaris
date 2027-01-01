package pluginspec

import (
	"path/filepath"
	"testing"
)

func TestWorkbenchTaskIsolation(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "plugin.json"), `{"name":"desk","extensions":{"ai.polarisagi":{"workbench":{"version":1,"name":"Desk","tasks":[{"title":"ok","prompt":"draft","target":"pkg:one"},{"title":"bad","prompt":"test","target":"/clear"},{"title":"broken","target":42}]}}}}`)
	p, err := Load(root, LoadOptions{})
	if err != nil || p.Workbench == nil || len(p.Workbench.Tasks) != 3 || !p.Workbench.Tasks[2].Invalid || p.Workbench.Tasks[0].Invalid || !p.Workbench.Tasks[1].Invalid || len(p.Diagnostics) == 0 {
		t.Fatal(p, err)
	}
}
