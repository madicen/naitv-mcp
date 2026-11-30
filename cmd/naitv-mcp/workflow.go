package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/madicen/naitv-mcp/internal/store"
	"github.com/madicen/naitv-mcp/internal/workflows"
	"github.com/spf13/cobra"
)

// Exit codes for `naitv-mcp workflow run`.
const (
	workflowExitOK       = 0 // all checks passed
	workflowExitFindings = 1 // workflow ran; findings or failed steps
	workflowExitError    = 2 // runner error (unknown workflow, bad args, store error)
)

func newWorkflowCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "workflow",
		Short: "List and run runnable workflows (server-executed check sequences)",
	}
	cmd.AddCommand(newWorkflowListCmd(), newWorkflowRunCmd())
	return cmd
}

func newWorkflowListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List runnable workflows and their params",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, err := cmd.Flags().GetString("db")
			if err != nil {
				return err
			}
			return listWorkflows(dbPath, os.Stdout)
		},
	}
}

func newWorkflowRunCmd() *cobra.Command {
	var kv []string
	var argsJSON, format string
	cmd := &cobra.Command{
		Use:   "run <name>",
		Short: "Run a workflow; exit 0 when ok, 1 on findings, 2 on runner error",
		Long: "Run a runnable workflow without a model. Suitable for git hooks, editor tasks, and agent hooks.\n" +
			"Exit codes: 0 = all checks passed, 1 = findings or failed steps, 2 = runner error.",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, err := cmd.Flags().GetString("db")
			if err != nil {
				return err
			}
			code := runWorkflow(cmd.Context(), dbPath, args[0], kv, argsJSON, format, os.Stdout, os.Stderr)
			if code != workflowExitOK {
				os.Exit(code)
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&kv, "arg", nil, "Workflow argument as key=value (repeatable)")
	cmd.Flags().StringVar(&argsJSON, "args-json", "", "Workflow arguments as a JSON object (merged before --arg)")
	cmd.Flags().StringVar(&format, "format", "report", "Output format: report or json")
	return cmd
}

func listWorkflows(dbPath string, w io.Writer) error {
	st, err := store.Open(dbPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()
	defs, err := workflows.ListDefs(st)
	if err != nil {
		return err
	}
	if len(defs) == 0 {
		fmt.Fprintln(w, "No runnable workflows.")
		return nil
	}
	for _, d := range defs {
		fmt.Fprintf(w, "%s\t%s\n", d.EntryName, d.Signature())
		if d.Description != "" {
			fmt.Fprintf(w, "  %s\n", strings.SplitN(d.Description, "\n", 2)[0])
		}
	}
	return nil
}

// parseWorkflowArgs merges --args-json and then --arg key=value pairs.
func parseWorkflowArgs(kv []string, argsJSON string) (map[string]any, error) {
	args := map[string]any{}
	if s := strings.TrimSpace(argsJSON); s != "" {
		if err := json.Unmarshal([]byte(s), &args); err != nil {
			return nil, fmt.Errorf("--args-json: %w", err)
		}
		if args == nil {
			args = map[string]any{}
		}
	}
	for _, pair := range kv {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("--arg %q: want key=value", pair)
		}
		args[strings.TrimSpace(k)] = v
	}
	return args, nil
}

// runWorkflow runs a workflow and writes the result; it returns the process
// exit code rather than exiting so it can be tested.
func runWorkflow(ctx context.Context, dbPath, name string, kv []string, argsJSON, format string, stdout, stderr io.Writer) int {
	if ctx == nil {
		ctx = context.Background()
	}
	if format != "report" && format != "json" {
		fmt.Fprintf(stderr, "naitv-mcp: --format must be report or json, got %q\n", format)
		return workflowExitError
	}
	args, err := parseWorkflowArgs(kv, argsJSON)
	if err != nil {
		fmt.Fprintf(stderr, "naitv-mcp: %v\n", err)
		return workflowExitError
	}
	st, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "naitv-mcp: open store: %v\n", err)
		return workflowExitError
	}
	defer st.Close()

	res, err := workflows.RunByName(ctx, st, name, args)
	if err != nil {
		if errors.Is(err, workflows.ErrInvalidArgs) {
			fmt.Fprintf(stderr, "naitv-mcp: %v\n", err)
		} else {
			fmt.Fprintf(stderr, "naitv-mcp: workflow %s: %v\n", name, err)
		}
		return workflowExitError
	}
	if format == "json" {
		fmt.Fprintln(stdout, res.JSON())
	} else {
		fmt.Fprintln(stdout, res.Report)
	}
	if !res.OK {
		return workflowExitFindings
	}
	return workflowExitOK
}
