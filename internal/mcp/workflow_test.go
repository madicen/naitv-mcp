package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/madicen/naitv-mcp/internal/store"
	"github.com/madicen/naitv-mcp/pkg/entry"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// seedWorkflow creates two small JSON tools and a runnable workflow using them.
func seedWorkflow(t *testing.T, st *store.Store) {
	t.Helper()
	for _, e := range []entry.Entry{
		{
			Kind: "tool", Name: "wf-lint", Body: "lint",
			Fields: map[string]string{
				"io_mode": "json",
				"exec": `cat >/dev/null; echo '{"findings":[{"path":"main.go","line":7,"rule":"unused","severity":"error",` +
					`"message":"x declared and not used","fix_hint":"remove x"}]}'`,
			},
		},
		{
			Kind: "tool", Name: "wf-ctx", Body: "context",
			Fields: map[string]string{"io_mode": "json", "exec": `cat >/dev/null; echo '{"context":"pkg main"}'`},
		},
		{
			Kind: "workflow", Name: "quality-gate", Body: "Run lint and gather context.\nSecond line.",
			Fields: map[string]string{
				"params": `[{"name":"root_path","description":"Project root","required":true}]`,
				"steps":  `[{"id":"lint","tool":"wf-lint","args":{"root_path":"{root_path}"}},{"id":"ctx","tool":"wf-ctx"}]`,
			},
		},
		// Collides with the wf-lint tool name: the tool must win.
		{
			Kind: "workflow", Name: "wf_lint", Body: "collides",
			Fields: map[string]string{"steps": `[{"id":"a","tool":"wf-ctx"}]`},
		},
		{
			Kind: "workflow", Name: "hidden", Body: "not exposed",
			Fields: map[string]string{"expose_as_tool": "false", "steps": `[{"id":"a","tool":"wf-ctx"}]`},
		},
	} {
		if _, err := st.Create(e); err != nil {
			t.Fatalf("Create %s: %v", e.Name, err)
		}
	}
}

func decodeWorkflowResult(t *testing.T, res *sdkmcp.CallToolResult) map[string]any {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %v", res.Content[0].(*sdkmcp.TextContent).Text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*sdkmcp.TextContent).Text), &out); err != nil {
		t.Fatalf("result is not JSON: %v", err)
	}
	return out
}

func TestServer_RunnableWorkflows(t *testing.T) {
	st := openTestStore(t)
	seedWorkflow(t, st)
	session, ctx := connectTestClient(t, st)

	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := toolNames(listed.Tools)
	for _, want := range []string{"run_workflow", "list_workflows", "quality_gate", "wf_lint", "wf_ctx"} {
		if !containsAll(names, want) {
			t.Fatalf("%s missing from tools: %v", want, names)
		}
	}
	if containsAll(names, "hidden") {
		t.Fatalf("expose_as_tool=false workflow registered: %v", names)
	}
	for _, tool := range listed.Tools {
		if tool.Name == "wf_lint" && tool.Description != "lint" {
			t.Fatalf("workflow overrode tool on name collision: %q", tool.Description)
		}
		if tool.Name == "quality_gate" {
			schema, _ := json.Marshal(tool.InputSchema)
			if !strings.Contains(string(schema), "root_path") || !strings.HasPrefix(tool.Description, "Run lint and gather context.") {
				t.Fatalf("quality_gate tool = %s / %q", schema, tool.Description)
			}
		}
	}

	// (a) the workflow's own tool.
	res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "quality_gate", Arguments: map[string]any{"root_path": "/repo"}})
	if err != nil {
		t.Fatalf("CallTool quality_gate: %v", err)
	}
	out := decodeWorkflowResult(t, res)
	if out["ok"] != false || out["workflow"] != "quality-gate" {
		t.Fatalf("result = %v", out)
	}
	report, _ := out["report"].(string)
	if !strings.Contains(report, "1. main.go:7 [unused] x declared and not used — FIX: remove x") || !strings.Contains(report, "pkg main") {
		t.Fatalf("report = %q", report)
	}

	// (b) run_workflow by entry name, including a non-exposed workflow.
	res, err = session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "run_workflow", Arguments: map[string]any{"name": "hidden"}})
	if err != nil {
		t.Fatalf("CallTool run_workflow: %v", err)
	}
	if out := decodeWorkflowResult(t, res); out["ok"] != true || out["report"] != "All checks passed.\n\nContext:\n[wf-ctx]\npkg main" {
		t.Fatalf("hidden result = %v", out)
	}

	// Runner failures are tool errors.
	for _, args := range []map[string]any{{"name": "quality-gate"}, {"name": "nope"}} {
		res, err = session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "run_workflow", Arguments: args})
		if err != nil {
			t.Fatalf("CallTool: %v", err)
		}
		if !res.IsError {
			t.Fatalf("expected IsError for %v", args)
		}
	}

	// (c) list_workflows.
	res, err = session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "list_workflows", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("list_workflows: %v %v", err, res)
	}
	text := res.Content[0].(*sdkmcp.TextContent).Text
	if !contains(text, "quality_gate(root_path)") || !contains(text, `run_workflow(name="hidden"`) {
		t.Fatalf("list_workflows = %s", text)
	}

	// Init bundle renders a call instruction, not the steps JSON.
	res, err = session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "initialize", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	bundle := res.Content[0].(*sdkmcp.TextContent).Text
	if !contains(bundle, "Runnable workflow: call `quality_gate`(root_path) — Run lint and gather context.") || contains(bundle, `"tool":"wf-lint"`) {
		t.Fatalf("bundle = %s", bundle)
	}
}

func TestServer_WorkflowToolHotReload(t *testing.T) {
	st := openTestStore(t)
	session, ctx := connectTestClient(t, st)
	seedWorkflow(t, st)

	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if !containsAll(toolNames(listed.Tools), "quality_gate") {
		t.Fatalf("quality_gate not hot-loaded: %v", toolNames(listed.Tools))
	}

	wf, err := st.GetByName("quality-gate")
	if err != nil {
		t.Fatalf("GetByName: %v", err)
	}
	if err := st.Delete(wf.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	listed, err = session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if containsAll(toolNames(listed.Tools), "quality_gate") {
		t.Fatalf("quality_gate still registered after delete: %v", toolNames(listed.Tools))
	}
	if !containsAll(toolNames(listed.Tools), "wf_lint") {
		t.Fatalf("tool removed along with workflow: %v", toolNames(listed.Tools))
	}
}
