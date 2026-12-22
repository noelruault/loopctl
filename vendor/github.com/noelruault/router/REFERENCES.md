# References

## AI coding benchmarks — refreshing the route table

`router` maps a checklist item's `[dN]` difficulty (1 trivial .. 5 hard) to a Claude model through the `-routes` table (`RouteTable`, route.go). *Which* model each difficulty band should point at is a capability-per-dollar judgement, and it goes stale as new Claude models ship. When re-deciding those model choices — "refresh the routes" — consult these coding-agent leaderboards for current scores, **filter each to the Claude models**, and weigh score against price to place a model in a band (cheap+capable-enough → low bands, top scorer → the hard band):

- Coding Agent Leaderboard (Hugging Face): <https://huggingface.co/spaces/taagarwa/coding-agent-leaderboard>
- SWE-bench: <https://www.swebench.com/>
- DeepSWE: <https://deepswe.datacurve.ai/>

These inform *which* Claude model sits in each band, not the band boundaries themselves. Whether routing saves money at all is a separate question, answered under [Measured results](#measured-results--what-each-router-change-is-actually-worth).

## Priority table — cost vs. effectiveness

Claude coding models ranked best-value-first, mapped to `[dN]` bands. **Price** is per 1M tokens (input / output) from the Claude model catalog; **Benchmark** is a coding-agent score (DeepSWE pass@1 where available) at the stated effort. Both are dated snapshots that go stale as new models ship — run `make update` for a paste-ready prompt that re-reads the leaderboards above and rewrites the block below (then review the diff and commit).

<!-- BEGIN benchmarks:auto — regenerated via `make update`; do not hand-edit -->
_Verified 2026-07-23. Sources: DeepSWE (data 2026-07-21), Claude model catalog. SWE-bench Verified sits saturated near ~80% for recent Claude models, so DeepSWE separates the top tier; SWE-bench and the HF Space are JS-rendered and were not machine-readable at this refresh._

| Model (pinned) | Price in/out ($/1M) | Benchmark | Route to | Use for |
|---|---|---|---|---|
| `claude-haiku-4-5` | 1 / 5 | not on the leaderboard (not a frontier coding agent) | d1–d2 | trivial/mechanical work + the `-triage-model` pre-pass. 200K context (others are 1M) |
| `claude-sonnet-5` | 3 / 15 (intro 2 / 10 to 2026-08-31) | DeepSWE 54% (max effort) | d3–d4 | the value workhorse — near-Opus coding at roughly half the per-token price |
| `claude-opus-4-8` | 5 / 25 | DeepSWE 59% (max effort) | d5 | hard/gnarly work; top capability at the standard Opus price |
| `claude-fable-5` | 10 / 50 | DeepSWE 70% (max effort) | d5 (opt-in) | only the hardest long-horizon work where +11pp is worth 2× the cost |

_At max effort on DeepSWE, `claude-sonnet-5` cost more per task ($26.40) than `claude-opus-4-8` ($13.22) — ~2× the steps and output tokens for a lower score._
<!-- END benchmarks:auto -->

Ready to paste:

    router run plan.md -routes "1-2:claude-haiku-4-5:low,3-4:claude-sonnet-5:medium,5:claude-opus-4-8:high" -triage-model claude-haiku-4-5 -escalate

Swap the `5:` band to `claude-fable-5` only when the plan's hardest items justify the premium.

The `:low`/`:medium`/`:high` suffix is each band's reasoning effort (a band's third field, `-routes "<band>:<model>[:<effort>]"`), which is how the paragraph below stops being advice and becomes configuration. `-escalate` retries a failed item once at the next band up, so a d2 item that haiku cannot finish reaches sonnet instead of stopping the walk; the retry costs a cycle, so it is opt-in.

**Per-token price is not per-task cost.** A cheaper-per-token model that needs more steps to finish can cost more end-to-end than a pricier, more capable one (see the per-task figures in the block above). So "route hard work to the cheaper model to save money" can backfire — judge cost-effectiveness on the router's own ledger (`cost_usd` per ticket), not the sticker. Lower bands run at lower effort, where the cheaper models keep their price edge.

## Measured results — what each router change is actually worth

Every routing change gets A/B'd through `eval/` and lands here with its caveats, null results included. Status after E001 to E005 in eval/EXPERIMENTS.md:

| change | verdict | evidence |
|---|---|---|
| triage rubric (`router.DifficultyBands`) | **keep**, small effect | +0.6/12 route agreement in two independent batches; systematically fixes implicit-d5 items. Details below. |
| per-band effort (`-routes ...:low`) | **directional only** | one walk run: same 5/5 accepted, 7% cheaper, 24% faster wall clock. k=1 cannot establish 7%. |
| routing vs no routing at all | **saves, on one mixed plan** | E005 frontier: routing $1.69 vs flat-sonnet $2.35 for the same 4/4, so 28% cheaper. E004: on an all-easy plan routing cost 4x flat-haiku. The saving tracks how mixed the plan is, not router itself. |
| `-escalate` | **UNMEASURED** | four walk arms produced zero failed cycles, so the retry never fired. The workload cannot create the condition it needs. |
| ledger every cycle (`outcome`) | **mechanically confirmed** | walk ledgers carry every cycle and the harness reads spend back from them; the failure tags are covered by unit tests only, for the same reason. |

### Routing does save money, on a plan the cheap model cannot finish alone

E005 (2026-07-31) built a workload where the cheap model genuinely fails (`eval/workloads/hardgo`) and measured every item against both models with `-only`, so no failure hides another. Acceptance is the hidden test suite; haiku cells are k=2, sonnet's easy cells k=1.

| item | label | haiku | haiku $ | sonnet | sonnet $ | frontier |
|---|---|---|---|---|---|---|
| item01 rune reverse | d1 | 2/2 | 0.07 | 1/1 | 0.31 | haiku |
| item02 semver precedence | d4 | 2/2 | 0.11 | 1/1 | 0.53 | haiku |
| item03 quoted CSV | d4 | **0/2** | 0.10 | 2/2 | 0.73 | sonnet |
| item04 bounded Fetch | d5 | 1/2 | 0.21 | 2/2 | 0.78 | sonnet |

Summing the frontier gives **$1.69 for 4/4** against **$2.35 for flat-sonnet**, a 28% saving at identical acceptance. `flat-haiku` is cheaper still at $0.49 but ships 2/4, so it is not competing. The mechanism is visible rather than inferred: haiku on item03 costs $0.10 and delivers nothing, so under-routing that item is $0.10 of waste on top of sonnet's $0.73.

**The shipped table is not the frontier.** Applied to this workload it costs at least $2.11 for the same 4/4, because it routes item02 to sonnet where haiku succeeds 2/2 ($0.42 of overpay) and item04 to opus where sonnet already succeeds 2/2. That is w07's calibration job, and it means the table currently sits at least 25% above optimal here while also being beaten by plain flat-sonnet.

**So the honest scope of the claim**: routing pays in proportion to how mixed a plan is. All-easy plans (E004) make it 4x worse than flat-cheap; mixed plans make it 28% better than flat-strong; a uniformly hard plan would make the two identical. And `[dN]` still does not predict capability, since item02 is labelled d4 and haiku clears it 2/2.

### On an easy plan, routing loses to a flat cheap model, and tokens are not what it moves

E004 (2026-07-31, k=2) finally ran the baseline every earlier claim assumed: one model for the whole plan, no table.

| arm | accepted | cost, mean of 2 | range | tokens |
|---|---|---|---|---|
| `routed` (1-2:haiku, 3-4:sonnet, 5:opus) | 5/5 | $1.39 | 1.19-1.58 | 10.7k |
| `flat-haiku` | 5/5 | **$0.35** | 0.35-0.36 | 12.6k |
| `flat-sonnet` | 5/5 | $1.48 | 1.44-1.53 | 9.7k |
| `flat-opus` | 5/5 | $1.93 | 1.87-1.98 | 9.1k |

Two conclusions, both narrow. Routing beat the all-premium table by 28% and **tied sonnet** (6%, overlapping ranges), while the flat cheap model shipped identical output for a quarter of routing's cost with no overlap at all. And token counts barely move across arms, with the cheapest arm spending the MOST tokens: routing changes what a token costs, not how many are used, so only `-effort` can reduce token count.

Routing can only pay where the cheap model would otherwise fail. That is why a workload with zero red cycles cannot show it in profit, and why every remaining money question is blocked on w04 in eval/SCOPE.md rather than on more arms.

### The walk run that measured nothing about routing, and why that matters

`eval -mode walk -workload tinygo -k 1`, five Go items (d1..d5 by the rubric), hidden acceptance tests, gate `go vet ./... && go test ./...`:

| arm | routes | accepted | cost | cycles | failed | secs |
|---|---|---|---|---|---|---|
| `routed` | 1-2:haiku, 3-4:sonnet, 5:opus | 5/5 | $1.53 | 5 | 0 | 188 |
| `routed-effort` | same + low/medium/high | 5/5 | $1.42 | 5 | 0 | 142 |
| `under` | 1-4:haiku, 5:sonnet | 5/5 | $0.61 | 5 | 0 | 158 |
| `under-escalate` | same + `-escalate` | 5/5 | $0.65 | 5 | 0 | 152 |

Read the last two rows before the first two. The deliberately-under-routed table shipped **the same 5/5** for **40% of the cost**: haiku handled everything up to the d4 interval-merge item, and sonnet cleared the d5 concurrency item under `-race`. Nothing failed anywhere, which is why `-escalate` has no result: it is only reachable through a red cycle.

So this workload has **no discriminating power over models**, and until that is fixed it cannot judge routing at all. On tasks this size, paying for sonnet and opus buys nothing measurable, which is itself worth knowing before quoting a route table as tuned. A workload that discriminates needs items a cheap model reliably fails, not merely items the rubric labels hard: the two are not the same thing, and this run is the proof.

### `-escalate` is untested

It reacts to a red cycle by retrying one band **heavier**, an idea taken from kimchi's orchestration instructions. No workload here has produced a red cycle, so nothing in this repository shows that it pays. It stays **off by default** until one does, and the honest comparison then is against an arm that splits the failed item into smaller ones, not against `under` alone.

## Triage rubric — what the measurement actually showed

The triage pre-pass carries a fixed d1..d5 rubric (`router.DifficultyBands`, triage.go) instead of a bare "1 trivial .. 5 hard". Measured 2026-07-30 against the un-annotated 12-item plan under `1-2:haiku,3-4:sonnet,5:opus`, 5 `claude-haiku-4-5` cycles per arm, labels hand-assigned:

| arm | batch 1 (ad-hoc, k=5) | batch 2 (harness, k=3) |
|---|---|---|
| `baseline`, bare "1 trivial .. 5 hard" | 9.6/12 (80%), range 9–11 | 10.3/12 (86%), range 9–12 |
| `shipped`, with the rubric | 10.2/12 (85%), range 9–11 | 11.0/12 (92%), range 11–11 |
| `rubric-lower-tiebreak` (candidate) | not run | 11.0/12 (92%), range 11–11 |

**The aggregate difference is inside the noise in both batches** (ranges overlap; baseline's best single run, 12/12, beat every rubric run); do not quote 80→85% or 86→92% as a win. What makes it worth keeping is that the same +0.6/12 gap appeared in two independent batches, in the same direction, with the same per-item cause. What reproduced is the *direction* of the errors:

- Fixed: the hard tail, in both batches. The item describing concurrent runners over one plan without naming a single primitive ("without two of them taking the same item") was marked d4 in 5/5 bare runs in batch 1 and d5 in 5/5 rubric runs; batch 2 repeated it (bare 4,5,5 → rubric 5,5,5), and the SIGINT-teardown item went bare 4,4,5 → rubric 5,5,5. Not keyword echo: those items name no rubric keyword.
- Introduced: mid-band inflation, but it did NOT replicate. A simple-parsing item drifted d2→d3 in 3/5 rubric runs in batch 1 and was correct in 3/3 rubric runs in batch 2, so the size of that cost is unresolved.
- The `rubric-lower-tiebreak` candidate ("when two bands both fit, take the lower one") is indistinguishable from `shipped` on the aggregate (11.0/12 both, identical range) and only marginally better on exact match (10.7 vs 10.3). **Not adopted**: it fixed two over-marks and introduced one under-mark, which is the trade in the wrong direction.

That trade is worth taking because the two error classes do not cost the same: under-marking buys a cycle that fails the gate and ships nothing, while over-marking overpays per token on work that still ships. Both arms annotated 12/12 items every run, and the longer prompt cost nothing measurable (~$0.11/cycle either way).

Caveats: one plan, one model, k=5, and the plan and its labels were authored together. Re-run before trusting it on a different workload.

Reproduce or extend it with the harness that now owns this measurement (`eval/README.md`); the workload and the pre-rubric prompt are checked in as arms, so the comparison is repeatable rather than a one-off:

    make eval ARGS='-mode triage -workload router-12 -arms shipped,baseline,rubric-lower-tiebreak -k 5 -run'

`rubric-lower-tiebreak` is the candidate fix for the mid-band inflation ("when two bands both fit, take the lower one"). Per-run records land in `eval/results/`.
