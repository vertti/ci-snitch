# ci-snitch Roadmap

## Status

Rewritten 2026-07-15 after a full-project review (analysis core, data layer, CLI/output, tests/CI/infra, plus an audit of the previous roadmap). Of the previous roadmap's 18 items, one shipped (7.1 typed constants), one half-shipped (3.1: `PRAGMA foreign_keys` landed; CASCADE + single-delete did not). Everything else carries forward, renumbered below alongside the new findings.

Verdict: the architecture is sound and needs no extraction work. The gaps are (1) **trust** — correctness bugs in the data layer and analyzers that skew the numbers users act on, (2) **regression protection** — the production GraphQL path and the orchestration service have zero test coverage, (3) CLI paper cuts. The priority order reflects that.

Coverage snapshot (2026-07-15): preprocess 98%, stats 97%, cost 94%, model 93%, analyze 82%, store 73%, output 68%, github 42%, cmd/ci-snitch 31%, app 0% in-package (61% incidentally via cmd tests), diag/system/smoke 0%. `internal/github/graphql.go` — the production hot path — has 0% coverage.

Item IDs: **D** data integrity, **A** analysis correctness, **T** tests, **U** CLI/UX, **P** performance, **F** feature depth, **H** housekeeping. `(was N.N)` marks carryovers from the previous roadmap.

## Current architecture

```
cmd/ci-snitch/      CLI: flag parsing, dependency wiring, format selection
internal/app/       Orchestrates fetch → preprocess → analyze pipeline
internal/github/    REST + GraphQL client; sliding-window run listing; batched hydration
internal/store/     SQLite cache (WAL, busy_timeout, prepared-statement batching)
internal/preprocess/Branch filter, dedup, rerun stat extraction, matrix grouping
internal/analyze/   Analyzers + post-processing. Engine runs analyzers sequentially
internal/cost/      Runner-label → multiplier model (default GitHub rates; self-hosted; larger runners)
internal/stats/     Outlier (log-IQR/MAD), CUSUM change-points, Mann-Whitney U
internal/diag/      Unified Diagnostic{Severity, Kind, Scope, Message, Err}
internal/output/    Formatters: table, JSON, markdown, llm
internal/system/    Subprocess helper with timeouts
internal/model/     Domain types; canonical RunDetail.Duration() (uses max job CompletedAt)
```

Analyzers in default order: `summary, steps, pipeline, runner, outlier, changepoint, failure, cost`.

## Verified still correct (do not redo)

- `RunDetail.Duration()` fallback logic; dedup/rerun-stat ordering in `Service.Run`; matrix grouping and per-(workflow, job) keying inside the changepoint analyzer; `ClampOutliers` before CUSUM; the three-regime Mann-Whitney strategy (exact/permutation/normal).
- `parseSince` handles all documented forms (`7d`, `2w`, `3mo`, dates) with good errors and tests.
- ANSI never leaks into pipes; progress goes to stderr only; JSON output cannot emit NaN/Inf (divisions zero-guarded); window-boundary duplicate runs are deduped by ID before analysis.
- Tokens never appear in logs or error bodies (GraphQL error strings truncated to 200 bytes).
- install.sh checksum verification; CI hygiene (SHA-pinned actions, `persist-credentials: false`, scoped permissions, `environment: release` gating the tap token); renovate config; all `nolint`s carry enforced justifications; test fixtures properly anonymized.

Removed from the old "already correct" list — disproven by this review:

- ~~"Diagnostics embedded in JSON and LLM output"~~ — only analyzer-produced diagnostics are; fetch/hydration/preprocess warnings never reach `result.Diagnostics` (D3).
- ~~"FK enforcement shipped"~~ — the pragma binds to a single pooled connection; other pool connections run without it (D1).
- ~~"Rate limit budget with safety margin"~~ — the budget audits the REST pool while hydration spends GraphQL points (D6).

---

## D — Data integrity (highest priority: make the cache and fetch trustworthy)

### D1. Apply SQLite pragmas to every pooled connection [S] ✅ done (completes 3.1)
- Shipped 2026-07-15: pragmas moved to DSN `_pragma` params so the driver applies `busy_timeout`/`journal_mode(WAL)`/`foreign_keys` to every pooled connection. Regression tests hold two pooled connections and assert all three pragmas, verify FK enforcement on the fresh connection, and reproduce the concurrent-writer `SQLITE_BUSY` failure (8 goroutines × 40 batched saves).
- Decision — no `ON DELETE CASCADE` (drops the 3.1 remainder for good): with `INSERT OR REPLACE` semantics the explicit child deletes must remain for pre-CASCADE databases anyway, so adding CASCADE to the schema would only create fresh-vs-existing schema divergence without removing any code.

### D2. Invalidate cached runs that were re-run [S] ✅ done
- Shipped 2026-07-15: `servableFromCache` compares the listing's `UpdatedAt` against the cached row's (`cachedUpdatedAt` map); a re-run bumps `UpdatedAt` so the stale attempt is re-fetched. `countRuns` uses the same rule, keeping the rate budget honest. Tests cover stale-refetch, fresh-cache-hit, and budget counting.

### D3. Surface fetch/hydration diagnostics in `result.Diagnostics` [S] ✅ done
- Shipped 2026-07-15: list/hydration/preprocess/cache-save diagnostics are collected through `fetchRunLists`/`hydrateAll`/`hydrateWorkflow` and appended to `result.Diagnostics`, so JSON/LLM output now carries partial-data caveats; the CLI prints them once at end of run (live `WARNING:` logs removed to avoid double-printing). The 1000-cap warning now fires once per window instead of once per page. Tests: `internal/app/service_test.go` (new — starts T1) with fake fetcher/store covering all four diagnostic paths; `TestFetchRuns_CapWarningEmittedOncePerWindow`.

### D4. No silent drops in GraphQL batch parsing [XS–S] ✅ done
- Shipped 2026-07-15: `parseBatchResponse` returns unaccounted runs (malformed payload, missing alias key) as `missed`; `fetchBatchGraphQL` hydrates them via REST with one aggregated `KindPartialData` warning. Null nodes keep their per-run warning. Also removed the dead `runByID` map and made the GraphQL endpoint a Client field (`graphqlURL`, default unchanged) so the layer is finally testable via httptest — first three behavior tests in new `graphql_test.go`; T2 builds on this.

### D5. GraphQL truncation diagnostic — and don't cache truncated runs [S] (was 3.2) ✅ done
- Shipped 2026-07-15: `pageInfo{hasNextPage}` selected on both connections; runs with >50 jobs or >50 steps/job are marked `RunDetail.Truncated`, produce one aggregated `KindPartialData` warning per fetch, and are analyzed but never cached (a cached row would serve incomplete data forever). Full pagination remains P2. Query verified against the live API.

### D6. Rate budget: audit the GraphQL pool, don't fall back to REST on rate-limit errors [S–M] ✅ done
- Shipped 2026-07-15: `RateLimitStatus` carries both pools; `checkRateBudget` audits GraphQL (falls back to core only when the API exposes no GraphQL pool, e.g. some GHE) and the abort names the pool. GraphQL `RATE_LIMITED` errors are typed; hydration stops with one aggregated `KindRateLimit` warning instead of falling back to REST at ~20× core spend.
- Deferred remainder: REST secondary-limit (`Retry-After`) backoff in `FetchJobs` workers — bounded by run count today; revisit after a real abuse-limit incident (consistent with the not-adopted central-limiter decision).

### D7. Ctrl+C must abort, not degrade to partial analysis [S] ✅ done
- Shipped 2026-07-15: cancellation skips REST fallback and per-run warning spam (one Ctrl+C previously manufactured N "failed to fetch jobs" warnings); `hydrateAll` propagates `gctx.Err()` so `Run` errors instead of analyzing a partial subset. Also wired `signal.NotifyContext` in `main` — SIGINT/SIGTERM now cancel gracefully (previously a hard kill; the context was never cancelled by signals at all). Verified live: SIGINT mid-run → `Error: ... context canceled`, exit 1.

### D8. Match REST's `filter=latest` in GraphQL job fetching [XS–S] ✅ done
- Shipped 2026-07-15: `filterBy:{checkType:LATEST}` on the `checkRuns` connection, matching REST's `filter=latest`; query verified against the live API.

### D9. Bounded GraphQL error-body reads [XS] (was 3.6) ✅ done
- Shipped 2026-07-15: error responses read via `LimitReader(64KiB)`; success responses guarded at 64MiB (pathological-payload guard, not a budget — an oversized payload fails JSON parse and takes the D4 REST fallback).

**D section complete** — release checkpoint (v0.25.0, fetch-layer hardening).

---

## A — Analysis correctness (make the numbers right)

### A1. Bound change-point segments by neighboring change points [S] ✅ done
- Shipped 2026-07-15: before/after segments bounded by the previous/next change point; Mann-Whitney compares adjacent segments only. Companion decision: segment means now come from the **clamped** series (what CUSUM saw) while significance stays on raw values (rank-based, outlier-robust) — with bounded segments a raw mean would let one extreme outlier manufacture a large "% change" (caught by `TestIntegration_OutlierDoesNotCauseChangepoint` during the fix).

### A2. Key change-point post-processing by (workflow, job) [XS] ✅ done
- Shipped 2026-07-15: `jobCounts` and `latestRegression` now key by `(WorkflowName, JobName)`, matching the analyzer and `groupOutliers`. Regression tests cover cross-workflow oscillation false positives and cross-workflow regression demotion.

### A3. Apply `--branch` to failure/rerun analysis [S] ✅ done
- Shipped 2026-07-15: `allDetails` is branch-filtered before rerun stats, dedup, and the engine, so failure rates, rerun stats, and cost all respect `--branch`. A branch filter matching zero runs now errors with the branch name instead of a generic preprocessing message.

### A4. Cost from all runs, not success-only [S] ✅ done
- Shipped 2026-07-15 (same PR as A3): `CostAnalyzer` reads `AllDetails` (fallback to `Details`), so failed/cancelled runs count toward billable minutes, `DailyRate`, and `PriorityScore`.

### A5. Unify runner core-count/cost label parsing [S] ✅ done
- Shipped 2026-07-15: shared `cost.ParseCoreCount` handles both the split (`-16-cores`) and adjacent (`32core`, `16vcpu`) conventions; `runners.go` delegates to it (16-core runners no longer get "undersized" advice) and `largerRunnerMultiplier` bills adjacent-convention labels — but only on recognized GitHub OS prefixes, so third-party vendor labels (Blacksmith etc.) are not billed at invented GitHub rates (pinned by test). Created `runners_test.go` (the analyzer previously had zero tests).

### A6. Skip queue-time for re-run attempts [XS] ✅ done
- Shipped 2026-07-15: queue time only computed for `RunAttempt <= 1`; a re-run's start-created gap measures "time until someone clicked re-run", not queue wait.

### A7. Fix outlier percentile gating for small n [S] ✅ done
- Shipped 2026-07-15: `percentileRank` uses midrank (ties contribute half), and the reporting gate is capped at the highest percentile a sample of size n can produce (`effectiveMinPercentile`). Small samples (5–19 runs) and duplicated worst values now report; `critical` (p99) achievable from n=50 instead of n=100. Tests: small-sample (n=8), tied-worst (n=30, two identical outliers), plus midrank unit tests.

### A8. Deterministic change-point p-values [S] (was 3.5) ✅ done
- Shipped 2026-07-15: `seededRNG(workflowID, jobName FNV-hashed, cp.Index)` feeds `MannWhitneyURand`; identical input yields identical p-values across invocations (pinned by a run-twice test on the Monte-Carlo permutation path).

### A9. CUSUM onset backtracking [S] ✅ done
- Shipped 2026-07-15: the reported index walks back over consecutive shifted-side points immediately before the alarm — commit/date attribution and segment splits now point at the onset, not the lagged detection. Deliberately consecutive-only rather than last-zero-of-the-statistic: the textbook estimator let slow noise drift drag the onset deep into the baseline (caught by `TestIntegration_GenuineSpeedupDetected`, which collapsed to −1.9%/p=0.29 under it).

### A10. Benjamini-Hochberg across change-point p-values [S] ✅ done
- Shipped 2026-07-15: `stats.BenjaminiHochberg` q-values computed across all change points in post-processing (before oscillation counting/dedup); `ChangePointDetail.QValue` exported in JSON; findings with q > α demoted to info/Minor. Live validation on cli/cli: 6 of 52 CPs had raw p < 0.05 but q > 0.05 — the predicted false-positive rate, now demoted. Post-selection caveat (CUSUM picks the split on the same data) documented here: q-values are still optimistic; treat borderline q as suggestive, not proof.

### A11. Non-overlapping failure-trend windows [XS] ✅ done
- Shipped 2026-07-15: trend compares the recent 7 days against the prior period only (both need ≥5 runs). Previously a 12%→20% week-over-week rise was diluted to "stable", and `--since 7d` made the trend structurally always stable.

### A12. Volatility labels need a minimum sample [XS] ✅ done
- Shipped 2026-07-15: `volatilityLabel` withholds the judgement below 10 runs (empty label; raw ratio still reported) — at small n, p95 is effectively the max and one slow run branded stable workflows "volatile". Applies to workflows and jobs via `computeStats`; step volatility stays numeric (its labeling lives in formatters, see U5).

### A13. Look up cost multiplier per run, not per first-seen job [S] ✅ done
- Shipped 2026-07-15: `IsSelfHosted`/`LookupMultiplier` evaluated per run; the breakdown's displayed multiplier tracks the most recent run by `CreatedAt`. Tested with a mid-window ubuntu→self-hosted migration in both orderings.

### A14. Statistical/labeling hygiene batch [S total] ✅ done
- ✅ Stats (2026-07-15): exact MW path enumerates value assignments with tie-aware U — the rank-position enumeration was **anti-conservative** on tied data (measured: p=0.31 reported where the tie-aware truth is 0.52); permutation p uses `(count+1)/(reps+1)`; normal approximation gets the continuity correction. Not adopted: tie-corrected sigma in the normal path (rare + corrects in the more-significant direction).
- ✅ Analyzers (2026-07-15): oversized-runner advice only claims "~Nx cost" with a known multiplier >1; macOS core fallback 4→3; `FailureKind` "unknown" without step data; `skipped` excluded from the failure denominator and `neutral` no longer a failure; step sort keyed per (workflow, job); `JobCostBreakdown` splits `SelfHostedMinutes` out of `BillableMinutes`.

**A section complete** — release checkpoint (v0.26.0, analysis correctness) — HOLD until `HOMEBREW_TAP_TOKEN` is rotated.

---

## T — Regression protection (pin the behavior before/while fixing it)

### T1. Tests for `internal/app` orchestration [M] (was 3.4) ✅ done
- Shipped 2026-07-15 (built up across the D2/D3/A3 PRs, completed in the T1 PR): `service_test.go` covers diagnostics plumbing (4 paths), cache partitioning incl. staleness + load-error fallback, budget abort (with no-hydration assertion) and non-fatal rate-limit read errors, branch filtering, all-filtered/no-branch-runs error paths, rerun-stats wiring into failure details, runner-label aggregation. Package coverage 0% → 91.5%.

### T2. Test the GraphQL layer; injectable endpoint [M] ✅ done
- Endpoint injection shipped with D4; the D4–D8 behavior tests plus unit tables for `parseGraphQLTime`/`graphqlConclusion`/`convertGraphQLJobs`/`truncateBody` (T2 PR) take `internal/github` from 42% (graphql.go at 0%) to **87.5%**. GHE note: `graphqlURL` is injectable but the CLI doesn't expose enterprise URLs yet — that's F-scope if ever requested.

### T3. Diagnostic consistency tests [S] (was 3.3) ✅ done
- 1000-cap once-per-window (D3 PR), no-node-ID REST fallback without false warnings, missing-runner-labels aggregation (T1 PR), truncation → one aggregated diagnostic (D5 PR).

### T4. Race detector in CI [S] ✅ done
- Shipped 2026-07-15: `mise run test-race` task + CI step after Test (full race suite ~passes locally in seconds).

### T5. Auth bootstrap and subprocess tests [S] ✅ done
- Shipped 2026-07-15: `auth_test.go` covers env-var, gh-missing, gh-unauthenticated, empty-token, and happy paths via fake `gh` scripts on PATH; `exec_test.go` covers stdout/not-found/stderr/timeout. Deadline kills now say "timed out" instead of `signal: killed` (was red).

### T6. Formatter coverage for primary features [S–M] ✅ done
- Shipped 2026-07-15: `richTestResult` fixture gains pipeline + runner findings (both table writers were 0%); `--raw-output` temp-file test (valid JSON + briefing pointer); `Progress` tested through a stderr pipe (real constructor, non-TTY branch, no-ANSI assertion). Package 68% → 78%.

**T section complete.**

---

## U — CLI & output UX

### U1. CLI paper-cut batch [S total] ✅ done
- Shipped 2026-07-15, all seven: dotted-repo regex (`next.js` detects), `SilenceUsage` on runtime errors, `--format` and `--raw-output` validated before any API call (was: full fetch then error), `--version` flag via cobra `Version:`, de-duplicated `list workflows:` prefix, `--raw-output` without `--format llm` errors, repo-detection failures surface the underlying cause.

### U2. Actionable error messages for common failures [S] ✅ done
- Shipped 2026-07-15: 404/401/403 map to guidance (spelling/private-token, expired-credentials, scope/SAML); a workflow filter matching nothing errors immediately listing available names (sorted, capped at 15); the no-runs error names an active `--workflow` filter; the client logger is wired so rate-limit sleeps and REST fallbacks are visible instead of silent hangs. Live-verified against the real API.

### U3. Record filter context in output meta [S] ✅ done
- Shipped 2026-07-15: `ResultMeta` gains `branch`/`workflow` (omitempty) and `since`; populated from the run options, flows into JSON/LLM automatically.

### U4. Markdown format parity [M] ✅ done
- Shipped 2026-07-15: markdown gains Failure Rates, Cost, Pipeline Structure, Runner Sizing, and Step-Level Timing sections (tables/lists mirroring the table formatter's content; names pipe-escaped). Unblocks F7.

### U5. LLM format quality [S] ✅ done
- Shipped 2026-07-15: deterministic ordering (category ties break lexicographically; conclusion max-pick tie-broken — both pinned by run-50-times tests); new `## Data Caveats` section narrates diagnostics and `## Glossary` defines volatility/persistence/q-value/billable semantics; volatile-step index keyed by (workflow, job); `[COST]` priorities gate on PriorityScore ≥ 50 like the suggestions.

### U6. Exit-code semantics for CI gating [M] ✅ done
- Shipped 2026-07-15: `--fail-on regression,failure-rate>N` exits 2 (vs 1 = operational error) with one `fail-on:` reason per tripped finding on stderr, printed even in quiet mode; conditions validated before any fetch. Document in README via H10.

**U section complete.**

### U7. Output polish batch [S total] ✅ done
- Shipped 2026-07-15: hours render as "2h30m"; `|` escaped in markdown/LLM table names; JSON emits `"diagnostics": []`/`"findings": []` instead of null (fixed at the formatter boundary); `Diagnostic.String()` shows the wrapped cause; percentile displays floor (no more "slower than 100% of runs"); `-q/--quiet` silences stderr entirely; `--format` shell completion; `--since 0d`/future dates rejected before any API call; `compactResult` comment matches the code.

---

## P — Performance

### P1. Batch cache hydration [M] (was 4.1) ✅ done
- Shipped 2026-07-15: `LoadRunDetailsByIDs` hydrates in 3 `IN`-clause queries per 500-ID chunk (placeholders only — bound args); `hydrateWorkflow` partitions then batch-loads (`partitionCached`), with batch-miss/error degradation to fetch; `LoadRunDetails` reimplemented on top (smoke benefits too). Benchmark, 500 runs: **13.2ms → 3.3ms (4×)**, ~1500 queries → 3.

### P2. Complete truncated runs [M] (was 4.2) ✅ done
- Shipped 2026-07-15 — simpler than the planned cursor pagination: truncated runs (>50 jobs or >50 steps/job) are refetched via REST, which paginates jobs fully and embeds complete steps. One REST call per monster run, result complete and **cacheable** (beats re-fetching it every scan); an Info note replaces the partial-data warning. REST-failure path keeps the run uncacheable with the old warning.

**P section complete.**

### P3. Eliminate sliding-window overlap [S] ✅ done
- Shipped 2026-07-15: the next window starts the day after the previous ends (the `created` filter is date-only, inclusive both ends). Seam days no longer double-listed/hydrated/budgeted/saved. Pinned by a disjoint-and-contiguous window test.

### P4. Recognize since-day boundary runs as cached [XS–S] ✅ done
- Shipped 2026-07-15: relative `--since` forms truncate to UTC midnight, matching the date-only API filter, so since-day runs finally match the cache's timestamp comparison. `--since 0d` still rejected (validated pre-truncation). Live: two consecutive 7d scans went from a steady "21 to fetch" every run to **808 cached, 0 to fetch**.

---

## F — Feature depth & scale (carried over; still valid)

### F1. Parallelism opportunity detection [S] (was 5.1) ✅ done
- Shipped 2026-07-16: `PipelineStage.PotentialSavings` = min(prev, cur) per sequential transition (thanks to F8, sequential now means genuinely-waited); table waits markers show "~Xm/run if parallel" (≥1min), LLM suggestions phrase it as an upper bound with "verify job dependencies first". No name-overlap dependency guessing — the estimate is explicitly labeled an estimate instead.

### F2. Workflow config diff at change points [S] (was 5.2) ✅ done
- Shipped 2026-07-16 (with F5): confirmed regressions are enriched post-analysis via `GetCommitInfo` — labeled `ci-config` (touched `.github/workflows/`) vs `code`. Bounded at 10 lookups per scan, deduped by SHA in-memory; the SQLite SHA cache is deferred until the call volume ever matters (H11 spirit).

### F3. Reusable workflow call-chain dedup [M] (was 5.3) — NEEDS PREMISE VALIDATION
- 2026-07-16: before building, validate the premise. `workflow_call` callees do not create separate workflow runs — their jobs execute inside the caller's run — so "duplicated findings across caller and callee" only occurs when a callee also runs standalone (e.g. both `workflow_call` and `push` triggers). Find a real repo exhibiting the duplication first; if it's rare, this is a not-adopted candidate.

**F section complete** apart from F3 (pending premise validation). Release checkpoint: v0.27.0 (pipeline insights & commit attribution).

### F4. Branch-aware failure analysis [S] (was 5.4) ✅ done
- Shipped 2026-07-16: `--branch-category {pr,main,all}` selects runs by trigger event (`pull_request` vs everything else) before all analysis — catches every PR branch at once, which `--branch` can't express. Recorded in `meta.branch_category`; validated before any API call.

### F5. Regression commit attribution [S] (was 5.5) ✅ done
- Shipped 2026-07-16 (with F2): files changed and +/− line counts in `ChangePointDetail` JSON, the markdown changepoint lines (bold **CI config change** marker), and the LLM investigation prompts ("it touched .github/workflows/ (2 files, +10/−14), so CI config is the first suspect").

### F6. Multi-repo config [M] (was 6.1) — DEFERRED (2026-07-16: keep this a simple single-repo CLI, per user)
- Config file with repo list + grouping; per-repo SQLite DBs under `~/.cache/ci-snitch/<owner>/<repo>.db`. Until then, a stopgap: the single shared `data.db` grows unboundedly with no pruning (`internal/store/sqlite.go:17-79`) — add `DELETE FROM runs WHERE created_at < ?` prune-on-open (needs a repo column or per-repo DBs to do properly).

### F7. PR comment bot [M] (was 6.2) — DEFERRED (2026-07-16: keep this a simple CLI, not a bot/integration, per user)
- `ci-snitch report --pr 123` posting a markdown base-vs-PR comparison; reusable GitHub Action wrapper. Depends on U4 (markdown parity) and U6 (exit codes).

### F8. Overlap-based stage detection [M] ✅ done
- Shipped 2026-07-16: jobs group by temporal overlap (a job starting while the stage still runs is concurrent, whatever the start stagger); a job starting after the stage ended is a new stage even under 30s. The `Sequential` flag becomes correct by construction — a stage break can only occur after the previous stage finished. Unblocks F1.

### F9. Partial re-run duration handling [M] ✅ done
- Shipped 2026-07-16: `preprocess.Run` excludes `RunAttempt > 1` from the duration series (with an aggregated diagnostic); re-run attempts remain in `AllDetails` for failure/rerun/cost analysis. A partial re-run's wall clock covers only the re-run subset and is not a comparable sample.

---

## H — Tooling & housekeeping

### H1. gitignore `local/` and coverage artifacts [XS] ✅ done (batch 1)

### H2. `mise run check`: order fmt before lint [XS] ✅ done (batch 1) — `lint` depends on `fmt`.

### H3. govulncheck in CI [S] (was 7.2) ✅ done (batch 2) — `mise run vuln` + fatal CI step (baseline verified by the introducing PR's own CI run).

### H4. `ci-snitch doctor` [S] (was 7.3) ✅ done — token, API reachability (shows both rate pools), cache openable, git remote (informational: failing it is a normal way to run the tool). All checks run even after a failure — the point is a full report; any hard failure exits non-zero.

**H section complete** (H11 stays deliberately deferred).

### H5. Fix install.sh Windows path [S] ✅ done (batch 3) — installer refuses Windows explicitly with a pointer to the release zip (the path could never succeed: archive holds `ci-snitch.exe`, target assumed `/usr/local/bin` + sudo).

### H6. Smoke test the production path [S] ✅ done (batch 2) — smoke hydrates via `FetchRunDetailsGraphQL` and finishes with engine + LLM formatter: fetch → store → analyze → render.

### H7. goreleaser: migrate deprecated `format` keys [XS] ✅ done (batch 1) — `formats: [tar.gz]` / `[zip]`.

### H8. Make the CI migration step real, or drop it [S] ✅ done (batch 2) — dropped; it re-ran `TestMigration` already covered by `mise run test`, and the migration unit tests construct genuine old-schema DBs.

### H9. Store-layer cleanups batch [XS total] ✅ done (batch 1)
- Labels stored as JSON (legacy comma rows still read); dead `idx_runs_status` dropped from schema and migrated DBs; cache read failures log a warning instead of silently re-fetching everything. (`runByID` went with D4.)

### H10. Docs batch [XS] ✅ done (batch 3) — README gains `--fail-on`/`--raw-output`/`-q` rows, a CI-gating section with exit-code semantics, `md` alias, completion, NO_COLOR. Linter adds remain opportunistic (config is already strict).

### H11. Versioned schema migrations [M] (was 7.4 — still deferred)
- Defer until a schema change actually demands it (D5's completeness column may be that moment).

---

## Q — Code quality (2026-07-17 maintainability review; no behavior bugs, debt that taxes the next change)

### Q1. Extract shared formatter decision logic + exhaustiveness guard [S] ✅ done
- `dominantFailingStep()`/`isRegressionSlowdown()` + `dominantStepShare`/`minCostPriorityScore` consts in `helpers.go`; the `> 0.6` vs `>= 0.6` drift resolved to `>=` (red test pinned the 3-of-5 disagreement). `analyze.AllTypes` + bucketing exhaustiveness test guard `groupByType`.

### Q2. Shared job-series views on AnalysisContext [M] ✅ done
- Memoized `ac.JobSeries()` (chronological per-(workflow, job) durations + `RunJobRef` back-refs) replaces the hand-rolled collection loops in changepoint and outliers; exported `JobKey` replaces the private redeclarations in summary/steps; postprocess's `wfJob`/`groupKey` and steps' local `wfJobName` unify into one package-level `wfJobName`. Deliberate deviations: summary keeps its collection loop (same pass also builds workflow/queue series, and it needs `time.Duration`), runners keeps its 3-field key (label axis), cost operates on `AllDetails` — forcing those in would be over-abstraction.

### Q3. Golden-file tests for output formatters [M] ✅ done
- Four goldens pin exact rendering of the anonymized `richTestResult()` fixture — `table_plain`/`table_colored`/`markdown`/`llm`, standard `-update` flag with first-diff-line failure messages. The package-global mutable ANSI vars became a `palette` struct (colored/plain constructors, derived per `Format` call; `TableFormatter` accepts an explicit override), so test order no longer matters and the colored table is testable at all.

### Q4. Store: dedupe single-item paths; hoist column lists [S] ✅ done
- `SaveRunDetail`/`LoadRunDetail` are one-element wrappers over the batch paths (`loadSteps`/`scanRun` deleted, −114 lines net); missing-run contract pinned as `sql.ErrNoRows` before the rewrite. `runCols`/`jobCols`/`stepCols` consts shared by all INSERT/SELECT sites.

### Q5. Export label constants; use them across analyze/output [S] ✅ done
- Exported `Volatility*`, `Issue*`, and `CommitKind*` constants; table.go's persistence/volatility/issue switches and llm.go's commit-kind switch now reference them (a label rename in analyze becomes a compile error, not dead coloring). Type constants used at all construction and `Name()` sites. Deviation: Type consts stay co-located with `AllTypes` in analyzer.go rather than scattered per-file — the registry is the more useful grouping.

### Q6. Finish the diag.Diagnostic migration [S] ✅ done
- Both deprecated `Warning = diag.Diagnostic` aliases deleted (github, preprocess); all 15 signature uses now say `diag.Diagnostic`. No external callers existed.

### Q7. Cost: OS-prefix pricing fallback; collapse speculative Model [S] ✅ done
- `osPrefixMultiplier` prices unknown GitHub images by OS prefix (macos*→10, windows*→2, ubuntu*/linux*→1) before the 1× default; red tests pinned `macos-16`→10 and `windows-2028`→2. Vendor labels still fall through. Table comment dated. `Model`/`DefaultModel` collapsed to package-level functions (no callers used the type).

### Q8. Event-category constants [S] ✅ done (folding into Run() rejected)
- `preprocess.Category{PR,Main,All}` constants shared by `FilterByEventCategory`, `applyRunFilters`, and the CLI's `validateBranchCategory`; the `(category == "pr") == isPR` trick unpacked into a named `wantPR`. **Folding into `Run()` rejected on inspection:** `applyRunFilters` deliberately narrows `allDetails` before `ComputeRerunStats` so the category filter reaches failure/rerun/cost consumers — moving it into `preprocess.Run` would scope it to the duration series only, reintroducing the A3 bug class, and would lose the flag-named early errors.

### Q9. Vestigial cleanup sweep [S] ✅ done
- Markdown honors `-v` (red test first): minor change points hidden behind a counted note, shown verbose — table parity. Deleted `WithMaxConcurrentJobs`, run-level GraphQL `DatabaseID` (+ its query selection), `diag.KindAuth`. Fixed the stale `detectStages` comment, two const-block doc comments, the stranded `RateLimitStatus` doc. Table writers uniform (void); `Engine.Run` checks `ctx.Err()` between analyzers; `defer s.Prog.Done()` replaces the five early-return calls; postprocess drop filter references `warningFailureRate`. Symmetric extraction done: `mdWriteSummaries/Changepoints/Outliers`, `llmWritePriorityRegressions/Failures/Costs` (both cyclo hotspots cleared).

### Q10. Test hygiene batch [M] ✅ done
- `fetcherFor(details...)` replaces the 5 hand-rolled fetcher clumps in `service_test.go` (incl. `baseFetcher`); persistence test now requires the slowdown to exist and asserts `PostChangeRuns` as a range (no vacuous pass, no pinned internal); duplicate default-semaphore concurrency test deleted (the tight-semaphore twin subsumes it, noted in a comment); `applyFailOnGate` takes `io.Writer` with reason-printing + exit-code-2 + clean-pass tests; migration test uses the realistic pre-v0.7 schema (NOT NULLs, FK refs, indexes incl. the later-dropped `idx_runs_status`); preprocess `makeDetail` sets WorkflowID 100 so `TestComputeRerunStats` no longer keys on a zero value.
- Deviation: the eight analyze fixture builders stay — on inspection they encode per-analyzer shapes (steps, costs, conclusion mixes, matrix variants); a parameterized mega-builder would trade visible fixture intent for option-func indirection. Revisit only if a new analyzer needs a ninth.

### Q11. github: shared rate-reset wait; classify errors everywhere [S] ✅ done
- `waitForRateReset(ctx, resp)` + `restRateFloor` const replace the two copy-pasted sleep blocks. `classifyAPIError` applied in `fetchRunsWindow`/`FetchJobs`/`GetCommitInfo` (red tests: SAML 403 in job fetch, 401 in run listing). `GetCommitInfo` 404 gets its own message — the SHA is gone, not the repo.

### Q12. app: build cache state once; slim WorkflowFetcher [M] ✅ done
- `cacheIndex` (per-workflow cached UpdatedAt + incomplete set) built once after `fetchRunLists` and shared by `countRuns` and `partitionCached` — each previously rebuilt it with repeated store queries; `idx.servable(wfID, run)` replaces the `servableFromCache` data clump at call sites. Helpers no longer thread `*Options` for one field (`hydrateAll`/`hydrateWorkflow` take `verbose bool`).
- `FetchRunDetails` dropped from `WorkflowFetcher` — the service only ever calls the GraphQL method (REST fallback lives inside `github.Client`); the fake's delegation stub went with it.

**Explicitly fine as-is (do not "fix"):** the three formatters' presentation independence; `internal/github` as one package (fallback seam is one-directional and documented); `Service.Run`'s phase decomposition; `cmd/smoke` untested (it is the test harness); `cmd/ci-snitch` 49.7% / store 75.9% coverage (wiring and error tails); tiny packages `diag`/`system`/`cost`.

---

## R — Real-world scan findings (2026-11-26; cold 30-day scan of a private monorepo: 10.8k runs, 32 workflows, third-party 4- and 16-vCPU runners)

Each finding was checked against the raw API, job logs or the cache. Filling the cache took five invocations and about 45 minutes, so the fetch problems come first.

### R1. HTTP timeout on every API request [XS] ✅ done
- The first invocation sat silent for 30 minutes until it was killed. Its goroutine dump shows two batches parked in `http2ClientConn.roundTrip` under `doGraphQL`: `gh.NewClient` got no timeout and the context has no deadline, so a stalled response waited forever.
- `gh.WithTimeout(requestTimeout)` (30s) on the shared client bounds REST and GraphQL alike (red test: `NewClient` built a client with a 0s timeout). A stalled batch now errors into the existing REST fallback instead of blocking.

### R2. Rate-limit errors that are not typed `RATE_LIMITED` fall back to REST [S] ✅ done
- GitHub answered some batches with a GraphQL error whose message is "API rate limit already exceeded for user ID …" and no `RATE_LIMITED` type, and others with HTTP 403 (secondary limit). `doGraphQL` recognized only the type, so both took the generic path and fell back to REST: the 20x core-pool spend D6 exists to prevent.
- A response is now a rate limit when it has the type, when its error message or non-200 body says "rate limit", or when it is a 429 (red tests for all three untyped shapes: 45 REST calls each before). A 403 that does not say so still falls back, because SSO and permission errors arrive as 403 too. The `X-RateLimit-Remaining` header went unused: every observed and documented shape carries the wording.
- The sentinel became a `rateLimitError` holding GitHub's message, so the diagnostic reads "GitHub rate limit hit (You have exceeded a secondary rate limit. …); skipped hydration of N runs". Non-200 errors show the API error's `message` instead of raw JSON.
- A secondary limit now ends that workflow's hydration where it used to continue through REST. The scan then reports partial data (R4); waiting and running again is left to the caller.
- This is the "real secondary-limit incident" the central-limiter entry under "Items intentionally not adopted" waits for. The classification fix comes first; a limiter only if it recurs.

### R3. The pre-flight budget underestimates cost tenfold and reads a counter hydration does not spend from [S–M]
- A 20-run batch costs 10 points, not 1. Measured with `rateLimit{cost}`: 1, 3, 5 and 10 points for batches of 1, 5, 10 and 20 runs. The estimate printed "~592 calls" for a scan that drained the 5,000-point pool.
- The REST `/rate_limit` snapshot said 3,995 points remained while GraphQL responses carried `X-RateLimit-Remaining` between 0 and 4 at the same moment. Two counters with different reset times answered for one token, alternating per request. Fix: budget in points per batch, `max(1, round(0.51 × runs))`, which fits all four measurements and prices the smaller batches R5 produces at their real cost (20 single-run batches cost 20 points, not 10). Trust the headers on GraphQL responses over the REST snapshot.
- `checkRuns(first:50)` sets the price: each run requests 51 connections. `first:20` would cost 0.21 points per run, and the truncation path (P2) already completes the rare larger run.
- ✅ Shipped: the budget is in points, priced per workflow with `BatchPoints`, `max(1, round(0.51 × runs))` per batch. Seven batch sizes measured with `rateLimit{cost}` match it, and a cold scan estimated at 166 points spent exactly 166.
- Open, and now measured: the token really has two GraphQL counters. Charged responses carried two different reset times, and that scan spent 135 points on one counter and 31 on the other. Any single reading, REST snapshot or response header, shows only one of them, so the pre-flight check compares the whole cost with one counter's remainder. It errs on the safe side unless the counter it did not read is the empty one, which is the case that started this entry. No fix chosen: a request refused on one counter might pass on the other, but that is undocumented behavior.

### R4. A partially hydrated scan exits 0 and reports as if complete [S] ✅ done
- After the pool drained, the two largest workflows were 17% and 26% hydrated. The run exited 0, printed two `[warn]` lines, and ranked its priority findings from the partial set.
- ✅ Shipped: the result records each workflow whose listed runs were not all hydrated (`meta.incomplete`), derived by comparing the listed runs in the selected `--branch-category` with the runs hydrated in full, so it holds whatever the cause and a run left truncated counts as missing. Table, markdown and LLM output lead with a notice that names up to five of them, most missing first, and `--fail-on partial-data` exits 2. A scan that hydrated nothing no longer says "no runs found": it says none of the N listed runs could be fetched and gives the first warning. `cmd/smoke` now runs the service path and fails if a healthy scan reports partial data.
- Not adopted: waiting in-process for the reset or a `Retry-After`. A command-line tool should not sleep for minutes; whatever calls it decides whether to wait. A second run fetches only the runs the cache lacks, so the caller's loop is: `--fail-on partial-data` exits 2, wait, run again.

### R5. Batches of 20 time out on job-heavy workflows [S] ✅ done
- For a workflow with 6 jobs of about 50 steps each, 41 of 43 batches returned 502 or 504 and fell back to 20 REST calls apiece: 8.5 minutes for 854 runs. The first invocation logged 102 such fallbacks.
- Reproduces on a public repo: a 7-day `cli/cli` scan (998 runs) logged four 502 fallbacks.
- Halving the batch was built first and measured slower: it removed every REST fallback, but the heavy workflows took about twice as long, because a batch of 10 for such a workflow needs 6 to 10 seconds where 20 REST calls in parallel need about one. A cold two-day fetch went from 60 s to 92 s.
- Shipped instead: after two timed-out batches in a row the rest of that workflow goes straight to REST. A single timeout between successes still costs only its own batch. A 200 with an empty body, which GitHub also returns near its time limit, counts as a timeout. Ten days of the heaviest workflow (303 runs, cold): 191 s with 15 of 16 batches waiting out the limit, then 42 s with 2. Same REST calls, same results.

### R6. Skipped runs are hydrated [S] ✅ done
- 3.2k of the 10.8k listed runs (30%) had conclusion `skipped`: comment- and label-triggered workflows whose job `if:` was false. They have no timed jobs, yet each one costs hydration points. Fix: keep them for counts, skip hydration.
- Shipped: a run whose conclusion is `skipped` is carried from the listing as it is, never fetched and never counted in the rate budget. In the cache behind this scan all 3,302 such runs had only skipped jobs, zero duration and no steps. A cold two-day fetch went from 780 hydrated runs to 555. Reports are unchanged except that a job that only ever appears skipped no longer shows as a zero-minute cost row, and the missing-labels count no longer includes skipped jobs.

### R7. The whole-series outlier clamp flattens a short genuine regime [S] ✅ done
- A deploy job ran at a 5.3-minute median for six runs, then at 20 minutes for the remaining 230. The fence computed from the whole series (IQR 1.0 min around 22 min) clamped all six early runs up to 17.6 min. The change point landed on the right commit but was reported as "+12%, minor" instead of roughly +275%, and a later 2-minute shift took the headline.
- Amends the "`ClampOutliers` before CUSUM" entry under "Verified still correct": sound for detection, wrong as the source of the reported levels. Fix: report segment levels as raw medians, and clamp against a local window so a run of consecutive points counts as a level, not as outliers.
- Shipped: segment levels are medians of the raw durations, and the clamp that feeds CUSUM leaves a run of `MinSegment` consecutive values beyond the same fence alone, because that is a level and not a set of outliers. On the scan above the change point at the culprit commit now reads +272% (5m20s to 19m52s, critical). `before_mean` and `after_mean` keep their names and now hold medians.
- Shipped after that: the regression dedup kept the latest slowdown per job, so the later +11% step was still the headline and the +272% step was filed as minor. A job's consecutive slowdowns that hold are now one regression: the level before the first, the level after the last, the commit of the largest, and `slowdowns` says how many it spans. The scan above reads +314% (5m20s to 22m6s) over 2 slowdowns at the culprit commit.

### R8. Cost ignores runner size where it matters most [M]
- GraphQL hydration carries no labels, so 11.5k jobs were priced at 1x and only REST-fallback runs had labels at all. Third-party labels (`<vendor>-16vcpu-…`) are priced 1x by design, which understated the 16-vCPU test workflows fourfold next to a 4-vCPU deploy job. Fix: learn labels over REST by sampling each (workflow, job name) across the window, not once, because a job can move to another runner size under the same name (A13 prices per run for that reason). Report vCPU-minutes beside billable minutes.

### R9. Step-level hotspots and regressions are invisible [M] ✅ done
- Steps are reported as the top three per job by median, on successful runs only. Two regressions sat below that: an artifact upload that went from 12 s to 98 s, and a failure-only upload step that went from 2 s to 175 s (it runs only in failed jobs, which the duration series excludes). The widest single target, one test step summing to 14% of all runner time across two workflows, appears nowhere as a total. Fix: rank steps by total time across workflows and conclusions, and run change-point detection on step series.
- ✅ First half: the report has a Step Totals section, the ten step names with the most summed time over every workflow, job and conclusion, with their share of all job time (`step_totals` in JSON).
- ✅ Second half: change-point detection runs on every (workflow, job, step) series, over all runs in which the step itself succeeded, so a step that only runs in failed jobs is covered. Steps are categorized like jobs but apart from them, with their own multiple-comparison correction, and only the regressions are reported (`step_changepoint` findings, a Step Regressions section, `[STEP REGRESSION]` in the briefing). On the scan above it finds both regressions named here. `--fail-on regression` still looks at jobs only.

### R10. Queue time is always zero [S] ✅ done
- `run_started_at` equalled `created_at` on all 10,756 first attempts, so the Queue column never renders. Real waits exist: runs held by a concurrency group started their first job a mean 6.1 minutes after creation. Fix: queue = first job start minus run creation.
- Shipped: queue time is the wait from a run's creation to the first of its jobs that ran. In the cache behind this scan the two run fields were equal on all 8,985 first attempts, while 87 runs waited more than five minutes for their first job. The table tag and the LLM column now show the p95 beside the median and stay quiet below a minute, because a 5 to 7 second median is a runner picking the job up on every workflow. The deploy workflow reads median 7s, p95 27m34s.

### R11. Wording batch [XS–S]
- ✅ `[FLAKY]` on a pull-request workflow whose top failing steps were lint and compile: every workflow whose failures were spread over several steps got the label. A workflow is now flaky only when its re-runs that passed outnumber the runs that stayed failed; failures spread over steps are `mixed` (`[FAILING]` in the briefing), the table's triage row reads "Failing:", and the retry count says how many retried runs then passed (`passed_on_retry` in JSON). The default-branch half was dropped: where a failure happened is not evidence that it was flaky.
- ✅ "Undersized runner" for a 22-minute job that waits on a cloud API. The heuristic sees duration only, so the suggestion now asks ("is it CPU-bound? A larger runner shortens it only if so") and the briefing tags it `[undersized?]`. The JSON `issue` value is unchanged.
- ✅ More than twenty "has N outliers" bullets, many for sub-minute jobs. Each outlier now carries how far over its series median it ran (`excess`), a group sums it (`excess_total`), and the briefing lists the five groups that lost the most time, with that total, followed by one line for the rest.

### R12. HTML time map [M]
- An icicle of workflow → job → step, sized by runner time, answered "where does the time go" faster than any table in this scan. Candidate `--format html`.

### R13. Paper cuts found while fixing [XS]
- ✅ `-q` did not silence the client's `slog` lines: "GraphQL batch failed, falling back to REST" still reached stderr, because the client logger was wired to stderr whatever the flag said. Under `-q` it now writes nowhere.
- ✅ `cmd/smoke` passed while exercising nothing when its first workflow had no runs in the last 3 days ("No runs to hydrate", exit 0), and when the repo had no workflows. It now takes the first workflow that has runs, looks back 30 days when 3 hold none, and fails when there is still nothing to run on.
- ✅ When every run of one `--branch-category` failed to hydrate and other categories did not, the error read "no runs found for --branch-category". It now says none of the N listed runs could be fetched, with the first warning.
- ✅ The rate-limit warning did not say when to retry. It now ends with the time GitHub named (`Retry-After` on a secondary limit, the reset when the primary pool is empty); the partial-data notice repeats it and JSON carries it as `retry_at` on the diagnostic and as `meta.retry_at`. Nothing sleeps: the caller that waits (R4) reads the time.
- ✅ Two runs over the same data gave different reports wherever values tied: rankings had no tie-break, and the change-point and outlier analyzers emitted findings in map order. On the scan above about 25 of 550 findings differed between identical runs, including which steps made a job's top three. Every ranking now breaks ties by name and those analyzers walk their jobs in a fixed order; two back-to-back reports are byte-identical.
- ✅ Change-point rows, the regression line and the suggestions named a job without its workflow, so a `build` job in two workflows gave two indistinguishable lines. They now read `workflow / job`, as the outlier and step sections already did.
- ✅ A slowdown stayed a regression after the job had returned to its earlier level. On a 14-day scan all five regression flags were stale: four slowdowns undone within nine runs (too few runs after the change read as "inconclusive" before the reversal was looked at), and one that only ended a ten-run faster spell. The opposite also happened: a slowdown was called reverted because the next change point went the other way, however little. A slowdown is now a regression while the job ends the window notably above its median over all runs before the slowdown, with at least half of what the slowdown put on top of that level left (`prior_level`, `current_level` in JSON). Speedups are judged the same way: one that only undid a short slowdown, or that was lost again, is `reverted`. The table and markdown count reverted shifts and show them with `-v`, as they do minor ones.
- ✅ The markdown report listed every change point above info severity, whatever its category: 195 lines on a 33-day scan, 188 of them from oscillating jobs. It now lists the shifts that still stand, as the table does, and counts the rest in two lines.
- ✅ The briefing left oscillating jobs out altogether, and the table's "was X now Y" for them took Y from the last oscillating change point listed, not from the end of the series. The briefing now has the same list as the table, and both read the level at the end of the window: a job that drifted from 1m33s to 2m13s over 21 shifts read "now 1m41s (stable)".
- ✅ The permutation test behind change-point p-values ranked the samples again for each of its 10,000 shuffles. A value keeps its rank wherever a shuffle puts it, so it now ranks once and shuffles the ranks: one test went from 79 ms to 12 ms, a 33-day scan from 92 s to 78 s, with the same p-values.
- ✅ A job with three or more notable change points and two reversals was oscillating, all of it, including a slowdown it never went back on: a job that went from 2m52s to about 3m50s and wobbled there read as volatile, not slower. A shift such a job never went back on (every level after it notably past every level before it) is now a regression or a speedup; the wobble around it stays oscillating.

Order: R1, R2, R4, R7 (trust) → R3, R5, R6 (fetch cost) → R8–R10 → R11–R13.

---

## Verification gate

Every PR:
1. `mise run check` (fmt + lint + test).
2. `go run ./cmd/smoke` — update `cmd/smoke/main.go` to exercise any new functionality (and see H6).
3. `./bin/ci-snitch analyze cli/cli --since 7d` — eyeball output for regressions.
4. New analyzers / formatters: golden tests with anonymized data in `internal/*/testdata/`.

Every release tag: the release workflow **conclusion** must be `success` before any further work — a published release page is NOT success (goreleaser publishes it before the homebrew-tap step, which is exactly what failed silently for v0.24.0/v0.25.0). `HOMEBREW_TAP_TOKEN` is a ~90-day PAT (release environment); rotate it before it expires.

## Versioning

Thematic batch releases: tag a version when a roadmap section milestone lands (e.g. the D data-integrity batch, the A analysis-correctness batch), so each release has a coherent story and number-shifting fixes ship together with one explanation. Urgent fixes can still get an ad-hoc patch tag. Semver: minor for features, patch for fixes.

## Implementation order

First eight — unblocked, small, highest trust-leverage:

1. ~~**D1** SQLite pragmas per connection~~ ✅
2. ~~**A2** postprocess (workflow, job) keying~~ ✅
3. ~~**D3** diagnostics plumbing to JSON/LLM output~~ ✅
4. ~~**A3 + A4** branch filter for AllDetails + cost from all runs~~ ✅
5. ~~**D2** re-run cache invalidation~~ ✅
6. ~~**D4** GraphQL silent-drop warnings~~ ✅
7. ~~**U1** CLI paper-cut batch~~ ✅
8. ~~**T1** `internal/app` service tests~~ ✅ (all first-eight items complete)

Then: A1/A7/A8 (changepoint/outlier correctness) → D5/D6/D7 → T2/T3/T4 → remaining A → U → P → F. H items are opportunistic and can interleave; H1/H2 can ride along with any PR.

## Items intentionally not adopted

Carried forward from the previous roadmap (all still apply):

- **Splitting `Service.Run` into Planner/Hydrator/etc.** — already factored into helpers; no forcing function.
- **Central `golang.org/x/time/rate` limiter** — D6's targeted fixes cover the observed cases; revisit after a real secondary-limit incident.
- **Adopting `gonum`, `go-pretty`, `go-retryablehttp`** — no concrete pain.
- **Source-neutral data interface for GitLab/CircleCI** — defer until a second backend is real.
- **Migration-framework refactor before a schema change demands it** — see H11.

New this review:

- **Release signing / SBOM (cosign)** — checksums cover transport integrity; keyless signing is cheap but adds release-pipeline complexity with no current user demand. Revisit if distribution widens.
- **CONTRIBUTING.md** — no external contributors yet; the dev loop is documented in README/CLAUDE.md. Add when the first outside PR appears.
- **Config file for CLI defaults** — flags suffice at current surface area; F6's multi-repo config is the natural moment to introduce one.

From the R findings:

- **Waiting in-process for a rate-limit reset (R4)** — a CLI should not sleep for minutes; the caller owns the wait and the retry. Revisit only if callers ask for it as an explicit flag.
