package main

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vertti/ci-snitch/internal/output"
)

func newShowCmd() *cobra.Command {
	var (
		scan     scanFlags
		workflow string
		format   string
	)

	cmd := &cobra.Command{
		Use:   "show [owner/repo] <workflow|job>",
		Short: "Show one workflow or job: where its time goes, run by run and week by week",
		Long: `Show one workflow: its typical run as a waterfall of jobs, its job groups and its runs week by week.
Or show one job: its matrix shards side by side, its steps and its runs week by week.

A workflow is named by its exact name, its file (ci.yml or .github/workflows/ci.yml),
or a part of its name in any case that no other workflow shares. A name no workflow
matches is looked for among the jobs of every workflow, or of the --workflow one:
its exact name, with or without matrix values, or a part of one name in any case.

If no repository is specified, detects the GitHub remote from the current directory.`,
		Args:         cobra.RangeArgs(1, 2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if format == "md" {
				format = "markdown"
			}
			if !slices.Contains(output.ShowFormats, format) {
				return fmt.Errorf("unknown format %q (supported: %s)", format, strings.Join(output.ShowFormats, ", "))
			}
			if err := validateBranchCategory(scan.branchCategory); err != nil {
				return err
			}
			name := args[len(args)-1]
			svc, opts, closeStore, err := scan.open(args[:len(args)-1], "ci-snitch show <owner/repo> <workflow|job>")
			if err != nil {
				return err
			}
			defer closeStore()
			opts.Workflow = workflow

			v, err := svc.Show(cmd.Context(), opts, name)
			if err != nil {
				return err
			}
			for _, d := range v.Diags() {
				svc.Prog.Log("%s", d)
			}
			if !scan.quiet {
				_, _ = fmt.Fprintln(os.Stderr)
			}
			return output.FormatView(cmd.OutOrStdout(), v, format)
		},
	}

	scan.register(cmd)
	cmd.Flags().StringVar(&workflow, "workflow", "", "look for the job in this workflow only")
	cmd.Flags().StringVar(&format, "format", "table", "output format: "+strings.Join(output.ShowFormats, ", "))
	_ = cmd.RegisterFlagCompletionFunc("format", cobra.FixedCompletions(output.ShowFormats, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}
