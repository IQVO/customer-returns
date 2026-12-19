# Mutation testing: residual mutants

Gate: `.gremlins.yaml` (`efficacy: 99`, `mutant-coverage: 97`, plain numbers), measured per package with
`gremlins unleash ./internal/domain/<pkg>/`. The `mutation-fast` CI job runs `make mutation`, which loops over
every package under `internal/domain` (`MUTATION_FAST_PKGS` in the Makefile, the one list) and stops at the
first package below a threshold; `ulimit -v 4000000` caps a runaway mutant.

## Wave 2: mutation on every PR (model-based tests)

Before this change the CI loop already visited every domain package, but `make mutation` ran only
`returnauthorization` (the two had drifted) and the CI loop had no explicit `|| exit 1` (GitHub's `bash -e`
still failed it), no memory cap and a 15-minute timeout; the job now runs
`make mutation` (same list for both), with a 30-minute timeout and the memory cap. The class-A package
(`returnauthorization`) and the three others are all in the loop.

Measured 2026-12-19 locally (gremlins v0.6.0, `.gremlins.yaml`, private GOCACHE, `go clean -testcache` first),
before = origin/develop, after = this branch:

| Package | Class | Before: killed / lived / not covered, efficacy, mutator coverage | After |
|---|---|---|---|
| network | C | 3 / 0 / 0, 100.00%, 100.00% | 3 / 0 / 0, 100.00%, 100.00% |
| returnauthorization | A | 88 / 0 / 2, 100.00%, 97.78% | 88 / 0 / 2, 100.00%, 97.78% |
| returnsperformance | B + D | 36 / 0 / 0, 100.00%, 100.00% | 36 / 0 / 0, 100.00%, 100.00% |
| shared | B + D | 40 / 0 / 0, 100.00%, 100.00% | 40 / 0 / 0, 100.00%, 100.00% |

Every package passes the gate before and after; no threshold changed. gremlins' operators were already all
killed, so the new model tests are measured by hand mutations instead (PBT.md, "Hand mutations (wave 2)": 34
mutants of guards, events, normalisation, aliasing and the service, all killed at 100 checks). The two NOT
COVERED mutants remain the `const` declaration below.

## Earlier measurement

Measured 2026-11-15:

| Package | Killed | Lived | Not covered | Efficacy | Mutator coverage |
|---|---|---|---|---|---|
| network | 2 | 0 | 0 | 100.00% | 100.00% |
| returnauthorization | 88 | 0 | 2 | 100.00% | 97.78% |
| shared | 40 | 0 | 0 | 100.00% | 100.00% |

Aggregate (`make mutation-full`, the weekly job): 130 killed, 0 lived, 2 not covered, efficacy 100.00%, mutator coverage 98.48%.

## Mutants that cannot be killed

| Package | File:line | Mutator | Why |
|---|---|---|---|
| returnauthorization | authorization.go:23:30 | ARITHMETIC_BASE | `ReturnAuthorizationTTL = 30 * 24 * time.Hour` is a `const` declaration. The Go coverage profile has no executable statement for it, so gremlins reports NOT COVERED however many tests read the value. |
| returnauthorization | authorization.go:23:35 | ARITHMETIC_BASE | Same declaration, second `*` operator. |

Two of 90 mutants make 97.78% the ceiling of mutator coverage for `returnauthorization`, which is why
`mutant-coverage` is 97 and not 99. The value itself is asserted by
`TestAuthorizeRaisesAuthorizedAndComputesExpiry` (expiry = authorizedAt + TTL).
