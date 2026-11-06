package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/madicen/naitv-mcp/internal/instructions"
	"github.com/madicen/naitv-mcp/internal/plugin"
	"github.com/madicen/naitv-mcp/internal/setup"
	"github.com/madicen/naitv-mcp/internal/store"
	"github.com/madicen/naitv-mcp/internal/tools"
	"github.com/madicen/naitv-mcp/internal/workflows"
	"github.com/modelcontextprotocol/go-sdk/auth"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Version is set at build time via -ldflags.
var Version = "0.1.0"

// Run registers all tools and starts serving over stdio.
func Run(st *store.Store) error {
	server := NewServer(st)
	return server.Run(context.Background(), &sdkmcp.StdioTransport{})
}

// RunHTTP serves MCP over streamable HTTP on addr. When token is non-empty,
// requests must include Authorization: Bearer <token>.
func RunHTTP(st *store.Store, addr, token string) error {
	server := NewServer(st)
	var handler http.Handler = sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server {
		return server
	}, &sdkmcp.StreamableHTTPOptions{JSONResponse: true})
	if token != "" {
		want := token
		verifier := func(_ context.Context, tok string, _ *http.Request) (*auth.TokenInfo, error) {
			if tok != want {
				return nil, auth.ErrInvalidToken
			}
			return &auth.TokenInfo{Scopes: []string{"mcp"}}, nil
		}
		handler = auth.RequireBearerToken(verifier, nil)(handler)
	}
	fmt.Fprintf(os.Stderr, "naitv-mcp: listening on http://%s\n", addr)
	return http.ListenAndServe(addr, handler)
}

// NewServer builds a configured MCP server without starting a transport.
func NewServer(st *store.Store) *sdkmcp.Server {
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "naitv-mcp", Version: Version}, nil)
	registerStaticTools(server, st)
	registerResources(server, st)
	registerPrompts(server, st)
	newDynamicToolRegistry(server, st).wire()
	return server
}

func textResult(text string) (*sdkmcp.CallToolResult, any, error) {
	return &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: text}},
	}, nil, nil
}

func toolError(format string, args ...any) (*sdkmcp.CallToolResult, any, error) {
	return &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: fmt.Sprintf(format, args...)}},
		IsError: true,
	}, nil, nil
}

type initializeArgs struct {
	Kinds string `json:"kinds,omitempty" jsonschema:"Comma-separated entry kinds to include (e.g. rule,tool). Empty means all init-delivery kinds."`
}

type listEntriesArgs struct {
	Kind string `json:"kind,omitempty" jsonschema:"Entry kind to filter by (e.g. repo, note, doc). Empty means all kinds."`
	Tags string `json:"tags,omitempty" jsonschema:"Comma-separated tags to filter by (AND logic). Empty means no tag filter."`
}

type getEntryArgs struct {
	IDOrName string `json:"id_or_name" jsonschema:"Entry ID or name to look up."`
}

type searchEntriesArgs struct {
	Query string `json:"query" jsonschema:"Search query string."`
}

type addEntryArgs struct {
	Kind  string `json:"kind" jsonschema:"Entry kind (e.g. repo, note, doc, tool)."`
	Name  string `json:"name" jsonschema:"Entry name (must be unique among active entries)."`
	Body  string `json:"body,omitempty" jsonschema:"Free-form body text."`
	Fields string `json:"fields,omitempty" jsonschema:"JSON object of key/value string pairs."`
	Tags  string `json:"tags,omitempty" jsonschema:"Comma-separated tags."`
	Group string `json:"group,omitempty" jsonschema:"Display group for this entry in the TUI."`
	Agent string `json:"agent,omitempty" jsonschema:"Name of the agent proposing this entry."`
}

type updateEntryArgs struct {
	ID     string `json:"id" jsonschema:"ID of the active entry to update."`
	Name   string `json:"name,omitempty" jsonschema:"New name (leave empty to keep existing)."`
	Body   string `json:"body,omitempty" jsonschema:"New body text (leave empty to keep existing)."`
	Fields string `json:"fields,omitempty" jsonschema:"JSON object of key/value pairs to merge in."`
	Tags   string `json:"tags,omitempty" jsonschema:"New comma-separated tags (leave empty to keep existing)."`
	Group  string `json:"group,omitempty" jsonschema:"New display group (leave empty to keep existing)."`
	Agent  string `json:"agent,omitempty" jsonschema:"Name of the agent proposing this update."`
}

type installPluginArgs struct {
	Source string `json:"source" jsonschema:"Plugin source: URL, local path, or registry name."`
}

type listAvailablePluginsArgs struct {
	RegistryURL string `json:"registry_url,omitempty" jsonschema:"Registry URL to query (default: public registry)."`
}

type uninstallPluginArgs struct {
	Name string `json:"name" jsonschema:"Plugin name to uninstall."`
}

type setProjectArgs struct {
	ProjectDir string `json:"project_dir" jsonschema:"Absolute path to the project root."`
	EnableLint string `json:"enable_lint,omitempty" jsonschema:"Set to true to enable the lint tool."`
}

type runWorkflowArgs struct {
	Name string         `json:"name" jsonschema:"Workflow name (entry name or its tool name)."`
	Args map[string]any `json:"args,omitempty" jsonschema:"Workflow arguments object, e.g. {\"root_path\":\"/repo\"}."`
}

// staticToolNames are reserved: runnable workflows with these names are not
// exposed as their own tools (they remain reachable via run_workflow).
var staticToolNames = map[string]bool{
	"initialize": true, "list_entries": true, "get_entry": true, "search_entries": true,
	"add_entry": true, "update_entry": true, "list_tools": true, "install_plugin": true,
	"list_plugins": true, "list_available_plugins": true, "uninstall_plugin": true,
	"set_project": true, "generate_continue_config": true, "export_entries": true,
	"run_workflow": true, "list_workflows": true,
}

func registerStaticTools(s *sdkmcp.Server, st *store.Store) {
	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "initialize",
		Description: "Return the user's standing instructions, rendered from context entries marked for initialization (rules, tooling preferences, workflows, agent roles, repos, facts, notes). Call this at the start of a session to work the way the user prefers. Entries marked on-demand are not included here; fetch those with get_entry or search_entries when relevant.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, args initializeArgs) (*sdkmcp.CallToolResult, any, error) {
		entries, err := st.List("", nil)
		if err != nil {
			return toolError("initialize error: %v", err)
		}
		initEntries := instructions.FilterInitByKinds(entries, parseTags(args.Kinds))
		ids := make([]string, 0, len(initEntries))
		for _, e := range initEntries {
			ids = append(ids, e.ID)
		}
		_ = st.RecordAccessBatch(ids)
		return toolResult(instructions.Render(initEntries), structuredEntries(initEntries))
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "list_entries",
		Description: "List active context entries, optionally filtered by kind and/or tags.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, args listEntriesArgs) (*sdkmcp.CallToolResult, any, error) {
		entries, err := st.List(args.Kind, parseTags(args.Tags))
		if err != nil {
			return toolError("list_entries error: %v", err)
		}
		return toolResult(formatEntries(entries), structuredEntries(entries))
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "get_entry",
		Description: "Get a single context entry by ID or name.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, args getEntryArgs) (*sdkmcp.CallToolResult, any, error) {
		if args.IDOrName == "" {
			return toolError("id_or_name is required")
		}
		e, err := st.Get(args.IDOrName)
		if err != nil {
			e, err = st.GetByName(args.IDOrName)
			if err != nil {
				return toolError("entry not found: %s", args.IDOrName)
			}
		}
		_ = st.RecordAccess(e.ID)
		return toolResult(formatEntry(e), map[string]any{"entry": structuredEntry(e)})
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "search_entries",
		Description: "Full-text search over active context entries.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, args searchEntriesArgs) (*sdkmcp.CallToolResult, any, error) {
		if args.Query == "" {
			return toolError("query is required")
		}
		entries, err := st.Search(args.Query)
		if err != nil {
			return toolError("search error: %v", err)
		}
		ids := make([]string, 0, len(entries))
		for _, e := range entries {
			ids = append(ids, e.ID)
		}
		_ = st.RecordAccessBatch(ids)
		return toolResult(formatEntries(entries), structuredEntries(entries))
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "add_entry",
		Description: "Propose a new context entry for review. The entry is queued as pending until approved in the TUI. To propose an executable tool, set kind=\"tool\" and include an \"exec\" field containing the shell command.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, args addEntryArgs) (*sdkmcp.CallToolResult, any, error) {
		if args.Kind == "" {
			return toolError("kind is required")
		}
		if args.Name == "" {
			return toolError("name is required")
		}
		fields, err := parseFields(args.Fields)
		if err != nil {
			return toolError("invalid fields JSON: %v", err)
		}
		result, err := proposeEntry(st, entryProposalSpec{
			Kind:       args.Kind,
			Name:       args.Name,
			Group:      args.Group,
			Body:       args.Body,
			Tags:       parseTags(args.Tags),
			Fields:     fields,
			ProposedBy: args.Agent,
		})
		if err != nil {
			return toolError("add_entry error: %v", err)
		}
		text, err := marshalProposalResult(result)
		if err != nil {
			return toolError("%v", err)
		}
		return toolResult(text, result)
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "update_entry",
		Description: "Propose an update to an existing active entry. The update is queued as pending until approved in the TUI.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, args updateEntryArgs) (*sdkmcp.CallToolResult, any, error) {
		if args.ID == "" {
			return toolError("id is required")
		}
		fields, err := parseFields(args.Fields)
		if err != nil {
			return toolError("invalid fields JSON: %v", err)
		}
		result, err := proposeEntry(st, entryProposalSpec{
			TargetID:   args.ID,
			Name:       args.Name,
			Group:      args.Group,
			Body:       args.Body,
			Tags:       parseTags(args.Tags),
			Fields:     fields,
			ProposedBy: args.Agent,
		})
		if err != nil {
			return toolError("update_entry error: %v", err)
		}
		text, err := marshalProposalResult(result)
		if err != nil {
			return toolError("%v", err)
		}
		return toolResult(text, result)
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "list_tools",
		Description: "List all active executable tool entries (kind=tool entries with an exec field).",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, _ struct{}) (*sdkmcp.CallToolResult, any, error) {
		defs, err := tools.ListDefs(st)
		if err != nil {
			return toolError("list_tools error: %v", err)
		}
		return toolResult(formatToolDefs(defs), structuredToolDefs(defs))
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name: "run_workflow",
		Description: "Run a runnable workflow (a fixed sequence of checks executed by the server) and return one JSON result. " +
			"Read its \"report\" field: it is either \"All checks passed.\" or a numbered list of fixes. Use list_workflows to see names and params.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, args runWorkflowArgs) (*sdkmcp.CallToolResult, any, error) {
		if strings.TrimSpace(args.Name) == "" {
			return toolError("name is required")
		}
		res, err := workflows.RunByName(ctx, st, args.Name, args.Args)
		if err != nil {
			return toolError("run_workflow: %v", err)
		}
		return toolResult(res.JSON(), res)
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "list_workflows",
		Description: "List runnable workflows (server-executed check sequences) with their params. Run one with run_workflow or its own tool name.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, _ struct{}) (*sdkmcp.CallToolResult, any, error) {
		defs, err := workflows.ListDefs(st)
		if err != nil {
			return toolError("list_workflows error: %v", err)
		}
		return toolResult(formatWorkflowDefs(defs), structuredWorkflowDefs(defs))
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "install_plugin",
		Description: "Install a naitv-mcp plugin from a URL, local file path, or plugin name looked up in the registry. Proposes all plugin entries as pending.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, args installPluginArgs) (*sdkmcp.CallToolResult, any, error) {
		if args.Source == "" {
			return toolError("source is required")
		}
		result, err := plugin.Install(st, args.Source)
		if err != nil {
			return toolError("install_plugin: %v", err)
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Plugin %q v%s installed.\n\n", result.Manifest.Name, result.Manifest.Version)
		if len(result.Proposed) > 0 {
			fmt.Fprintf(&sb, "Proposed %d entries (pending TUI approval):\n", len(result.Proposed))
			for _, n := range result.Proposed {
				fmt.Fprintf(&sb, "  + %s\n", n)
			}
		}
		if len(result.Skipped) > 0 {
			fmt.Fprintf(&sb, "\nSkipped %d entries (already exist):\n", len(result.Skipped))
			for _, n := range result.Skipped {
				fmt.Fprintf(&sb, "  ~ %s\n", n)
			}
		}
		if len(result.Warnings) > 0 {
			sb.WriteString("\nWarnings:\n")
			for _, w := range result.Warnings {
				fmt.Fprintf(&sb, "  ! %s\n", w)
			}
		}
		sb.WriteString("\nReview and approve entries in the naitv-mcp TUI (Review tab).")
		sb.WriteString("\nExecutable tools hot-reload after approval (no server restart needed).")
		if len(result.Proposed) > 0 {
			sb.WriteString("\nThen call set_project to point the tools at your project directory.")
		}
		return textResult(sb.String())
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "list_plugins",
		Description: "List all installed plugins with version, source, and entry count.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, _ struct{}) (*sdkmcp.CallToolResult, any, error) {
		pluginEntries, err := st.List("plugin", nil)
		if err != nil {
			return toolError("list_plugins: %v", err)
		}
		if len(pluginEntries) == 0 {
			return textResult("No plugins installed. Use install_plugin to install one.")
		}
		var sb strings.Builder
		for _, pe := range pluginEntries {
			fmt.Fprintf(&sb, "plugin: %s  v%s\n", pe.Name, pe.Fields["version"])
			if pe.Fields["author"] != "" {
				fmt.Fprintf(&sb, "  author:  %s\n", pe.Fields["author"])
			}
			fmt.Fprintf(&sb, "  source:  %s\n", pe.Fields["source"])
			fmt.Fprintf(&sb, "  entries: %s\n", pe.Fields["entry_count"])
			if pe.Body != "" {
				fmt.Fprintf(&sb, "  desc:    %s\n", pe.Body)
			}
			sb.WriteString("\n")
		}
		return textResult(strings.TrimRight(sb.String(), "\n"))
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "list_available_plugins",
		Description: fmt.Sprintf("Fetch and display plugins available in the naitv-plugins registry. Default: %s", plugin.DefaultRegistryURL),
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, args listAvailablePluginsArgs) (*sdkmcp.CallToolResult, any, error) {
		registryURL := args.RegistryURL
		if registryURL == "" {
			registryURL = plugin.DefaultRegistryURL
		}
		reg, err := plugin.LoadRegistry(registryURL)
		if err != nil {
			return toolError("list_available_plugins: %v", err)
		}
		if len(reg.Plugins) == 0 {
			return textResult("Registry contains no plugins.")
		}
		return textResult(formatRegistry(reg))
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "uninstall_plugin",
		Description: "Remove an installed plugin and all of its entries (active and pending) from naitv-mcp.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, args uninstallPluginArgs) (*sdkmcp.CallToolResult, any, error) {
		if args.Name == "" {
			return toolError("name is required")
		}
		result, err := plugin.Uninstall(st, args.Name)
		if err != nil {
			return toolError("uninstall_plugin: %v", err)
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Plugin %q uninstalled.\n", result.Name)
		if len(result.Removed) > 0 {
			fmt.Fprintf(&sb, "\nRemoved %d entries:\n", len(result.Removed))
			for _, n := range result.Removed {
				fmt.Fprintf(&sb, "  - %s\n", n)
			}
		}
		if len(result.Missing) > 0 {
			sb.WriteString("\nNot found (may have been manually deleted):\n")
			for _, n := range result.Missing {
				fmt.Fprintf(&sb, "  ? %s\n", n)
			}
		}
		sb.WriteString("\nDynamic tools hot-reload automatically after approval.")
		return textResult(sb.String())
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name: "set_project",
		Description: "Prepare verification tools for a project. Tools that declare a " +
			"project_root parameter keep working_dir={project_root} (pass the path on each " +
			"build/vet/test call). Other tools get working_dir set to project_dir. " +
			"Direct write, not a proposal. Optionally enables the lint tool.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, args setProjectArgs) (*sdkmcp.CallToolResult, any, error) {
		projectDir, err := setup.ResolveDir(args.ProjectDir)
		if err != nil {
			return toolError("project_dir: %v", err)
		}
		if projectDir == "" {
			return toolError("project_dir is required")
		}
		enableLint := args.EnableLint == "true"
		result, err := setup.SetProject(st, projectDir, enableLint, false)
		if err != nil {
			return toolError("set_project: %v", err)
		}
		var sb strings.Builder
		if len(result.Updated) > 0 {
			fmt.Fprintf(&sb, "Updated tools for project %s:\n", projectDir)
			for _, n := range result.Updated {
				fmt.Fprintf(&sb, "  ✓ %s\n", n)
			}
			sb.WriteString("Tools with a project_root param use working_dir={project_root}; pass the path on each call.\n")
		}
		if len(result.Skipped) > 0 {
			sb.WriteString("\nAlready correct (skipped):\n")
			for _, n := range result.Skipped {
				fmt.Fprintf(&sb, "  ~ %s\n", n)
			}
		}
		if len(result.Updated) > 0 {
			sb.WriteString("\nDynamic tools hot-reload automatically after approval.")
		} else {
			sb.WriteString("No changes needed — all tools already point at the correct directory.")
		}
		return textResult(sb.String())
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "generate_continue_config",
		Description: "Generate the text of a .continue/config.yaml file wired to use this naitv-mcp server.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, _ struct{}) (*sdkmcp.CallToolResult, any, error) {
		defs, _ := tools.ListDefs(st)
		toolNames := make([]string, 0, len(defs))
		for _, d := range defs {
			toolNames = append(toolNames, d.Name)
		}
		binaryPath, err := os.Executable()
		if err != nil {
			binaryPath = "naitv-mcp"
		}
		return textResult(setup.ContinueConfig(toolNames, binaryPath))
	})

	sdkmcp.AddTool(s, &sdkmcp.Tool{
		Name:        "export_entries",
		Description: "Export all entries as JSON (schema_version, exported_at, entries). Use for backup or sync between machines.",
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest, _ struct{}) (*sdkmcp.CallToolResult, any, error) {
		var buf strings.Builder
		if err := st.ExportJSON(&buf); err != nil {
			return toolError("export_entries error: %v", err)
		}
		text := buf.String()
		var structured map[string]any
		_ = json.Unmarshal([]byte(text), &structured)
		return toolResult(text, structured)
	})
}

func registerOne(s *sdkmcp.Server, def tools.Def) {
	desc := def.Description
	if desc == "" {
		desc = fmt.Sprintf("Run: %s", def.Exec)
	}
	if def.Disabled {
		desc = "[disabled] " + desc
	}

	tool := &sdkmcp.Tool{
		Name:        def.Name,
		Description: desc,
		InputSchema: dynamicToolInputSchema(def.Params),
	}

	captured := def
	s.AddTool(tool, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		var raw map[string]any
		if len(req.Params.Arguments) > 0 {
			_ = json.Unmarshal(req.Params.Arguments, &raw)
		}

		var result tools.Result
		if captured.IsJSON() {
			if raw == nil {
				raw = map[string]any{}
			}
			result = tools.RunJSON(ctx, captured, raw)
		} else {
			args := make(map[string]string, len(captured.Params))
			for _, p := range captured.Params {
				if v, ok := raw[p.Name].(string); ok {
					args[p.Name] = v
				}
			}
			result = tools.Run(ctx, captured, args)
		}
		out := &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: result.Format()}},
		}
		// Text mode: non-zero exit is often expected (e.g. failing tests).
		// JSON mode: treat process failure as a tool error.
		if result.Error != "" || (captured.IsJSON() && result.ExitCode != 0) {
			out.IsError = true
		}
		return out, nil
	})
}

// registerWorkflow exposes a runnable workflow as its own MCP tool. Tool
// definitions are resolved at call time so later-installed tools are used.
func registerWorkflow(s *sdkmcp.Server, st *store.Store, wf workflows.Def) {
	desc := wf.Description
	if desc == "" {
		desc = fmt.Sprintf("Run workflow %s", wf.EntryName)
	}
	desc += " (Runs a fixed sequence of checks server-side; read the \"report\" field of the JSON result.)"

	captured := wf
	s.AddTool(&sdkmcp.Tool{
		Name:        wf.Name,
		Description: desc,
		InputSchema: dynamicToolInputSchema(wf.Params),
	}, func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		var raw map[string]any
		if len(req.Params.Arguments) > 0 {
			_ = json.Unmarshal(req.Params.Arguments, &raw)
		}
		res, err := workflows.RunDef(ctx, st, captured, raw)
		if err != nil {
			return &sdkmcp.CallToolResult{
				Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: fmt.Sprintf("%s: %v", captured.Name, err)}},
				IsError: true,
			}, nil
		}
		// Findings are not tool errors; IsError is reserved for runner failures.
		return &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: res.JSON()}},
		}, nil
	})
}

func dynamicToolInputSchema(params []tools.Param) map[string]any {
	properties := map[string]any{}
	required := []string{}
	for _, p := range params {
		prop := map[string]any{
			"type":        "string",
			"description": p.Description,
		}
		properties[p.Name] = prop
		if p.Required {
			required = append(required, p.Name)
		}
	}
	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func parseTags(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseFields(s string) (map[string]string, error) {
	if s == "" {
		return nil, nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, err
	}
	return m, nil
}
