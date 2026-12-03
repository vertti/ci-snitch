# ci-snitch

[![CI](https://github.com/vertti/ci-snitch/actions/workflows/ci.yml/badge.svg)](https://github.com/vertti/ci-snitch/actions/workflows/ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/vertti/ci-snitch)](https://goreportcard.com/report/github.com/vertti/ci-snitch)
[![Release](https://img.shields.io/github/v/release/vertti/ci-snitch)](https://github.com/vertti/ci-snitch/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

CI performance intelligence for GitHub Actions. Detect regressions, flaky pipelines, cost hotspots, and volatile jobs — then pinpoint the commit that caused it.

ci-snitch analyzes your workflow history and surfaces what matters: where your CI minutes go, which pipelines are unreliable, what got slower (and whether it stuck), and where to invest effort for maximum impact.

## Features

- **Triage header** — top offenders by CI time, volatility, and active regressions at a glance
- **Change point detection** — a rank-sum test over the 20 runs either side of each run dates the run and commit where a job got slower (or faster), and whether the change stuck
- **Oscillation detection** — volatile jobs that bounce up/down are separated from real regressions
- **Failure & flakiness analysis** — failure rates, conclusion breakdowns, rerun tax, and failing step attribution
- **Step-level timing** — identifies which steps within a job consume the most time
- **Overview** — where the job time goes: runner hours per week for the ten largest rows (workflows, or the job groups of a workflow that holds over half of the job time), and how much ran in cancelled and failed runs (`overview` in JSON)
- **Wait per push** — how long a pull-request push waits for its runs, from the first run's creation to the last one's end: the median, the 90th percentile, and which workflow ends last how often and by how much (`push_wait` in JSON only). A push is the runs of one commit created within two minutes of the first; later runs of the commit, re-runs, and pushes that were cancelled or waited for approval are left out
- **Shortlist** — what costs runner time now, ranked by runner hours per week; the table, markdown and briefing open with the first five (`shortlist` in JSON): the five largest steps, with the date and commit if one got slower; the workflow that ends last on pushes, with the waiting that speeding it up could save at most; each workflow's time in failed runs; time in cancelled runs; and job regressions. A row has to cost at least 1% of all runner time
- **Step totals** — time per step name summed across workflows, jobs and conclusions, so a step shared by many jobs shows up as one number
- **Step regressions** — steps that got slower and stayed slower, with the commit, including steps that only run in jobs that fail. A step that got slower in several jobs within two days is one line, for the job where it gained the most time
- **Cost estimation** — billable minutes by runner type (including self-hosted and larger runners) with daily rate and "bang for buck" priority scoring (in JSON output)
- **Volatility scoring** — p95/median ratio classifies each workflow as stable, variable, spiky, or volatile (in JSON output)
- **Outlier detection** — Log-IQR and MAD methods, grouped by job with worst-case summary (in JSON output)
- **Matrix job grouping** — collapses matrix variants into aggregate stats
- **LLM-ready output** — `--format llm` produces a briefing with context, prioritized findings, and structured JSON that Claude Code or similar tools can act on immediately
- **Multiple formats** — table (ANSI), JSON, markdown, and LLM
- **Local SQLite cache** — completed runs cached permanently, incremental fetches only

<picture>
  <img alt="ci-snitch analyzing cli/cli" src="doc/demo.svg">
</picture>

## Install

```bash
# Homebrew
brew install vertti/tap/ci-snitch

# Binary (macOS, Linux)
curl -fsSL https://raw.githubusercontent.com/vertti/ci-snitch/main/install.sh | sh
```

Authenticates via `GITHUB_TOKEN` env var, or falls back to the [GitHub CLI](https://cli.github.com) (`gh auth token`).

## Quick start

```bash
# From inside a GitHub repo — auto-detects owner/repo from git remote
ci-snitch analyze

# Or specify explicitly
ci-snitch analyze your-org/your-repo
```

That's it. Fetches the last 30 days of workflow data and shows you what matters.

## What it finds

**Where your CI time goes** — the ten largest rows by runner hours per week, each with its runs per week, typical (median) and slow (p95) wall-clock and its share of all job time. A row is a workflow, or a job group of a workflow that holds over half of the job time. Below it, the jobs of each workflow with median and p95; the table lists them for workflows with two or more jobs and more than two runs. The volatility score (p95/median) and billable minutes by runner type, with daily rate and "bang for buck" priority scoring, are in JSON.

**Pipeline critical path** — maps sequential and parallel stages within each workflow. Identifies what determines wall-clock time vs. what runs in parallel ("Deploy to Test: 43% of wall-clock, waits for tests").

**Performance regressions** — dates the run where a job got slower or faster, names a commit to start from, and says whether the change persisted. The date is an estimate: noise, or an odd run right at the boundary, can move it by a run or two. The commit is that of the job's first run on the default branch at or after that date (a tag with the branch's name reads as the branch), and it is where to start looking, not a verdict: a shift can begin in pull-request runs. A job that did not run on the default branch again gets the date alone. A slowdown is reported as a regression only while the job is still slower at the end of the window: one that was undone, or that only ended a short faster spell, is in the JSON only. A job that got faster in the last week of the scanned runs is listed under "Faster" with the runner hours a week it saves, at most five; older speedups are in the JSON only. Volatile jobs that bounce up/down are separated from real regressions so you don't chase noise. A shift is judged from the 20 runs on either side of it, so runs further away do not move it. To judge a shift at the start of the window, a scan also reads the 50 runs before it of each workflow that ran in it. Nothing else in the report counts those runs. A shift shows once five or six runs follow it, and a slowdown stops counting as a regression once six of the last ten runs are back at the earlier level. A level that held for under about a dozen runs before the job went back is not detected, and one has to hold for over half of the 30 runs before a later shift to become the level that shift is measured against.

**Failure hotspots** — failure rates with conclusion breakdowns (failure vs. cancelled vs. timed out), rerun tax, and failing step attribution. "tests: 23% failure rate — fails at: Lint and Format Check" gives an immediate triage target. A job that started after another failed job of its run had finished does not count towards the ranking, because its failure can follow from the first. JSON lists those steps as `later_failing_steps`.

**Step-level bottlenecks** — within each job, identifies which steps consume the most time, with median and p95 for each. "Docker build: median 2m, p95 7m, 36% of job" points at caching issues.

**Outliers** — flags runs and jobs that took way longer than normal, grouped by job with worst-case summary. Reported in JSON (`outlier` findings), not in the table or markdown.

The table, markdown and briefing leave out failure, pipeline and step lines for a workflow or job with fewer than 20 runs in the window, where a rate or a median moves with a single run. A workflow with five to 19 runs still gets its failure line once three of them failed. JSON has every finding.

## One workflow, job or step

```bash
ci-snitch show your-org/your-repo ci.yml
ci-snitch show your-org/your-repo test --workflow ci.yml
ci-snitch show your-org/your-repo "Set up Go"
```

`show` takes a workflow by its exact name, its file, or a part of its name that no other workflow shares; several matches are listed and nothing is fetched. It prints the workflow's typical run, the successful run with the median wall-clock, as a waterfall of its jobs from their start and end times. Below it are the workflow's job groups, as the overview lists them, and its runs week by week from `--since`, the last week as long as what is left of the window.

A name that matches no workflow is looked for among the jobs and steps: a job's exact name, with or without matrix values, then a step's exact name, then a part of one job's name, then a part of one step's. A job's matrix variants are one job: `show` lists them side by side, then its steps summed over them in successful runs, then its runs week by week, timed from the first variant's start to the last one's end. A step is listed in every job it runs in, with its typical and slow time in successful runs, the share of those executions that took over twice its typical time, and its runner hours per week. `--workflow` names the workflow to look in, and is how a job name that several workflows share is told apart.

Each view ends with what cutting its time by 15%, 30% and 50% would save per week: runner hours in proportion, and at most this much waiting on pull-request pushes. Waiting counts only the pushes whose last run to end it ran in, and each saves the cut of its typical time in that workflow (for a step, its longest typical time there), up to that run's lead over the next workflow to end; a push of one workflow has no lead to stop at. The saving assumes the cut time is on the path the push waits for, which a job running beside a longer one is not. When the default branch cannot be read, or a workflow is missing run details, waiting is shown as not known.

Last come links to runs worth opening, all successful: one at the middle (its own time can differ from a typical time interpolated between two runs), a slow one at the 95th percentile, and the slowest. A page is linked once. A job or step links to its job's page in the run.

`show` takes the same flags as `analyze` except `--fail-on` and `--raw-output`, and prints `table`, `json` or `markdown`. It fetches what `analyze` fetches, every workflow with the runs before the window, because which workflow ends a push last depends on all of them.

## Output formats

```bash
# Human-readable table (default)
ci-snitch analyze owner/repo

# JSON — pipe to jq, feed to an LLM, build dashboards
ci-snitch analyze owner/repo --format json

# Markdown — paste into GitHub issues or PR comments
ci-snitch analyze owner/repo --format markdown

# LLM — structured context for Claude Code or similar tools
ci-snitch analyze owner/repo --format llm
```

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `[owner/repo]` | auto-detect | Repository to analyze; if omitted, detected from git remote |
| `--since` | `30d` | How far back: `7d`, `2w`, `3mo`, or `2026-01-01` |
| `--branch` | all | Filter to a specific branch |
| `--branch-category` | all | Filter by trigger: `pr` (pull_request runs), `main` (everything else) |
| `--workflow` | all | Filter to a specific workflow name |
| `--format` | `table` | `table`, `json`, `markdown`, or `llm` |
| `--no-cache` | false | Bypass local cache, fetch fresh |
| `--include-failures` | false | Include failed runs in analysis |
| `--fail-on` | none | Exit 2 when conditions match: `regression`, `failure-rate>N`, `partial-data` (comma-separated) |
| `--raw-output` | none | With `--format llm`: write the full JSON to a file, keep the briefing compact |
| `-q` | false | Quiet: suppress all progress and diagnostic output on stderr |
| `-v` | false | Verbose output with per-phase timing |

`markdown` can be abbreviated `md`. Shell completion is available via `ci-snitch completion <shell>`. `NO_COLOR` disables ANSI output.

## CI gating

```bash
# Fail the pipeline (exit code 2) on any confirmed regression or a failure rate above 25%
ci-snitch analyze your-org/your-repo --since 14d -q --fail-on "regression,failure-rate>25"
```

Exit codes: `0` clean, `1` operational error, `2` a `--fail-on` condition matched.

`regression` looks at jobs; step regressions are reported but do not trip it. `failure-rate>N` is checked against every workflow that ran, including the ones the report leaves out (a rate under 5%, fewer than five runs). JSON lists them all under `reliability`.

A scan that could not fetch every run (a rate limit, failed batches) still reports, but every format leads with a partial-data notice naming the affected workflows, and JSON lists them under `meta.incomplete`. Add `partial-data` to `--fail-on` to exit 2 instead of trusting such a report.

ci-snitch does not wait for a rate limit to lift; that is the caller's call. When GitHub said when it lifts, the warning, the notice and `meta.retry_at` in JSON carry that time. Hydrated runs are cached, so a second run fetches only what is missing.

## Development

```bash
mise install              # toolchain pinned in mise.toml
mise run check            # format + lint + test
mise run smoke            # smoke test against cli/cli
```
