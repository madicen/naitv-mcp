package workflows

import (
	"context"
	"fmt"
	"strings"

	"github.com/madicen/naitv-mcp/internal/store"
	"github.com/madicen/naitv-mcp/internal/tools"
)

// ListDefs returns parsed runnable workflows from active workflow entries.
// Entries that fail to parse are skipped (plugin install validates them).
func ListDefs(st *store.Store) ([]Def, error) {
	entries, err := st.List("workflow", nil)
	if err != nil {
		return nil, fmt.Errorf("list workflow entries: %w", err)
	}
	var defs []Def
	for _, e := range entries {
		if !IsRunnable(e) {
			continue
		}
		d, err := ParseDef(e)
		if err != nil {
			continue
		}
		defs = append(defs, d)
	}
	return defs, nil
}

// Find returns the runnable workflow whose entry name or sanitised tool name
// matches name.
func Find(st *store.Store, name string) (Def, error) {
	defs, err := ListDefs(st)
	if err != nil {
		return Def{}, err
	}
	want := strings.TrimSpace(name)
	for _, d := range defs {
		if d.EntryName == want || d.Name == tools.SanitizeName(want) {
			return d, nil
		}
	}
	return Def{}, fmt.Errorf("runnable workflow %q not found", name)
}

// RunByName looks up a workflow and runs it against the currently active
// executable tools.
func RunByName(ctx context.Context, st *store.Store, name string, args map[string]any) (Result, error) {
	wf, err := Find(st, name)
	if err != nil {
		return Result{Workflow: name}, err
	}
	return RunDef(ctx, st, wf, args)
}

// RunDef runs wf against the currently active executable tools.
func RunDef(ctx context.Context, st *store.Store, wf Def, args map[string]any) (Result, error) {
	defs, err := tools.ListDefs(st)
	if err != nil {
		return Result{Workflow: wf.EntryName}, err
	}
	return Run(ctx, wf, args, defs)
}

// Signature renders a workflow's call shape, e.g. "quality_gate(root_path, paths?)".
func (d Def) Signature() string {
	names := make([]string, 0, len(d.Params))
	for _, p := range d.Params {
		n := p.Name
		if !p.Required {
			n += "?"
		}
		names = append(names, n)
	}
	return fmt.Sprintf("%s(%s)", d.Name, strings.Join(names, ", "))
}
