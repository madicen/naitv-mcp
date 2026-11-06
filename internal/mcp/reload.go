package mcp

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"sync"
	"time"

	"github.com/madicen/naitv-mcp/internal/store"
	"github.com/madicen/naitv-mcp/internal/tools"
	"github.com/madicen/naitv-mcp/internal/workflows"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type dynamicToolRegistry struct {
	server       *sdkmcp.Server
	store        *store.Store
	dynamicTools map[string]tools.Def
	// workflowTools holds runnable workflows registered as their own tools.
	workflowTools map[string]workflows.Def
	// warned tracks workflow name collisions already logged.
	warned    map[string]bool
	lastDBMod time.Time
	mu        sync.Mutex
}

func newDynamicToolRegistry(server *sdkmcp.Server, st *store.Store) *dynamicToolRegistry {
	return &dynamicToolRegistry{
		server:        server,
		store:         st,
		dynamicTools:  make(map[string]tools.Def),
		workflowTools: make(map[string]workflows.Def),
		warned:        make(map[string]bool),
	}
}

func (r *dynamicToolRegistry) wire() {
	r.initDBModTime()
	r.refresh()
	st := r.store
	st.OnChange(func() {
		r.refresh()
		r.notifyResources()
	})
	r.server.AddReceivingMiddleware(r.receivingMiddleware)
}

func (r *dynamicToolRegistry) initDBModTime() {
	mod, err := r.store.ModTime()
	if err == nil {
		r.lastDBMod = mod
	}
}

func (r *dynamicToolRegistry) receivingMiddleware(next sdkmcp.MethodHandler) sdkmcp.MethodHandler {
	return func(ctx context.Context, method string, req sdkmcp.Request) (sdkmcp.Result, error) {
		if method == "tools/list" {
			r.maybeRefreshFromDB()
		}
		return next(ctx, method, req)
	}
}

func (r *dynamicToolRegistry) maybeRefreshFromDB() {
	mod, err := r.store.ModTime()
	if err != nil || mod.Equal(r.lastDBMod) {
		return
	}
	r.lastDBMod = mod
	r.refresh()
	r.notifyResources()
}

func (r *dynamicToolRegistry) refresh() {
	defs, err := tools.ListDefs(r.store)
	if err != nil {
		fmt.Fprintf(os.Stderr, "naitv-mcp: dynamic tools: %v\n", err)
		return
	}
	wfDefs, err := workflows.ListDefs(r.store)
	if err != nil {
		fmt.Fprintf(os.Stderr, "naitv-mcp: workflows: %v\n", err)
		wfDefs = nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	want := make(map[string]tools.Def, len(defs))
	for _, d := range defs {
		want[d.Name] = d
	}

	// Runnable workflows exposed as their own tools. Tool entries and static
	// tools win on name collisions.
	wantWF := make(map[string]workflows.Def, len(wfDefs))
	for _, wf := range wfDefs {
		if !wf.ExposeAsTool {
			continue
		}
		_, toolClash := want[wf.Name]
		if toolClash || staticToolNames[wf.Name] {
			if !r.warned[wf.Name] {
				fmt.Fprintf(os.Stderr, "naitv-mcp: workflow %q not exposed as tool %q: name already used by a tool (use run_workflow instead)\n", wf.EntryName, wf.Name)
				r.warned[wf.Name] = true
			}
			continue
		}
		wantWF[wf.Name] = wf
	}

	// Removals first (both kinds) so a name moving between a workflow and a
	// tool entry is never removed after being re-added.
	var toRemove []string
	for name, old := range r.dynamicTools {
		newDef, ok := want[name]
		if !ok || !toolDefEqual(old, newDef) {
			toRemove = append(toRemove, name)
			delete(r.dynamicTools, name)
		}
	}
	for name, old := range r.workflowTools {
		newDef, ok := wantWF[name]
		if !ok || !reflect.DeepEqual(old, newDef) {
			toRemove = append(toRemove, name)
			delete(r.workflowTools, name)
		}
	}
	if len(toRemove) > 0 {
		r.server.RemoveTools(toRemove...)
	}

	var added int
	for name, def := range want {
		if _, ok := r.dynamicTools[name]; ok {
			continue
		}
		registerOne(r.server, def)
		r.dynamicTools[name] = def
		added++
	}
	for name, wf := range wantWF {
		if _, ok := r.workflowTools[name]; ok {
			continue
		}
		registerWorkflow(r.server, r.store, wf)
		r.workflowTools[name] = wf
		added++
	}

	total := len(r.dynamicTools) + len(r.workflowTools)
	if added > 0 && total == added && len(toRemove) == 0 {
		fmt.Fprintf(os.Stderr, "naitv-mcp: registered %d dynamic tool(s)\n", added)
	}
}

func (r *dynamicToolRegistry) notifyResources() {
	ctx := context.Background()
	_ = r.server.ResourceUpdated(ctx, &sdkmcp.ResourceUpdatedNotificationParams{URI: bundleResourceURI})
}

func toolDefEqual(a, b tools.Def) bool {
	if a.Name != b.Name || a.Exec != b.Exec || a.WorkingDir != b.WorkingDir ||
		a.Description != b.Description || a.Disabled != b.Disabled || a.Timeout != b.Timeout {
		return false
	}
	if len(a.Params) != len(b.Params) {
		return false
	}
	for i := range a.Params {
		if a.Params[i] != b.Params[i] {
			return false
		}
	}
	if len(a.EnvAllowlist) != len(b.EnvAllowlist) {
		return false
	}
	for i := range a.EnvAllowlist {
		if a.EnvAllowlist[i] != b.EnvAllowlist[i] {
			return false
		}
	}
	return true
}
