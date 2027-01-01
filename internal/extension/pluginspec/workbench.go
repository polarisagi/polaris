package pluginspec

import (
	"encoding/json"
	"strings"

	"github.com/polarisagi/polaris/internal/protocol"
)

func loadWorkbench(docs []manifestDoc, ds *diagnostics) *protocol.Workbench {
	for _, doc := range docs {
		var ext struct {
			Workbench json.RawMessage `json:"workbench"`
		}
		if json.Unmarshal(doc.wire.Extensions[polarisNamespaceKey], &ext) != nil || len(ext.Workbench) == 0 {
			continue
		}
		var w struct {
			protocol.Workbench
			Tasks []json.RawMessage `json:"tasks"`
		}
		if json.Unmarshal(ext.Workbench, &w) != nil || strings.TrimSpace(w.Name) == "" || len(w.Tasks) == 0 {
			ds.errorf("workbench", doc.path, "polaris.workbench.shape", "invalid workbench")
			return nil
		}
		w.Workbench = protocol.Workbench{Version: w.Version, Name: w.Name, Description: w.Description, Greeting: w.Greeting, Context: w.Context}
		if w.Version != 1 {
			ds.warnf("workbench", doc.path, "polaris.workbench.version", "unsupported version %d", w.Version)
			return &w.Workbench
		}
		for i, raw := range w.Tasks {
			var t protocol.WorkbenchTask
			err := json.Unmarshal(raw, &t)
			t = protocol.WorkbenchTask{Title: t.Title, Prompt: t.Prompt, Target: t.Target, Invalid: t.Invalid}
			pkg, id, _ := strings.Cut(t.Target, ":")
			if err != nil || !agentPluginsNamePattern.MatchString(pkg) || !agentPluginsNamePattern.MatchString(id) ||
				strings.TrimSpace(t.Title) == "" || strings.TrimSpace(t.Prompt) == "" {
				ds.errorf("workbench", doc.path, "polaris.workbench.task", "invalid task %d", i)
				t.Invalid = true
			}
			w.Workbench.Tasks = append(w.Workbench.Tasks, t)
		}
		return &w.Workbench
	}
	return nil
}
