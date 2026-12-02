package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestShow_FormatsOtherThanTableJSONAndMarkdownFailBeforeFetching(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "dummy-token-no-network-expected")
	cmd := newRootCmd()
	out := new(bytes.Buffer)
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs([]string{"show", "owner/repo", "CI", "--format", "llm"})

	err := cmd.Execute()

	require.EqualError(t, err, `unknown format "llm" (supported: table, json, markdown)`)
}

func TestShow_TakesAtMostARepositoryAndAName(t *testing.T) {
	cmd := newRootCmd()
	out := new(bytes.Buffer)
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs([]string{"show", "owner/repo", "CI", "extra"})

	require.ErrorContains(t, cmd.Execute(), "accepts between 1 and 2 arg(s)")
}
