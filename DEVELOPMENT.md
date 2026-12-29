# Development Guide

This document provides guidance for anyone (human or AI) working on the PSG-Go codebase.

## Reference Materials
- See `README.md` for project overview, `docs` folder for design documentation, `benchmarks` for previous investigations
- Start with `WORKING_NOTES.md` (the current state) and `TODO.md` (everything that is not finished); see "Working documents" below
- Review GitHub issues for project-wide planning and cross-branch work streams

## Working documents

Each kind of information has one home:

| What | Where | Rule |
|---|---|---|
| The current state and the next steps | `WORKING_NOTES.md` | At most 300 lines. Rewrite it; do not add to it. |
| What is agreed and not built, built and not committed, open bugs, open questions, owed checks | `TODO.md` | One entry each. It leaves when the work is committed or the decision is withdrawn. |
| A decision, its concept and its reasons | a design document in `docs/plan` or `docs/decisions` | A `Status:` line near the top. |
| The diary: experiments, measurements, failed attempts | `docs/journal`, one file for each month | Not corrected later. Nobody should need it to learn what is true now. |

- **Say which state a design is in**: "agreed, not built", "built, not committed" or "committed". "Settled" and "done" do not say it.
- **When something is agreed**, write it in its design document and in `TODO.md` at once. A ruling that is only in the journal is lost.
- **When something is committed**, take it out of `TODO.md`, correct the status of its document, and correct the status of each document it supersedes.
- **Before you tune, fix or extend a component**, read "Agreed, not built" in `TODO.md`. If an agreed design would replace that code, raise it first.
- **Before a new phase of work**, check the entries of `TODO.md` and the status lines that it touches against the code, not against the notes.
- A status line is `Status: ` and one of: `proposed`, `agreed, not built`, `partly built`, `built`, `reference`, `withdrawn`, `superseded by` and the document that replaces it. More text may follow.
- `.githooks/check-docs`, which the pre-commit hook runs, checks the length of the notes and the form of the status lines. It cannot check that a status is true.

## Concurrency Safety
- Think deeply and systematically about concurrency issues, especially regarding potential orders of operations
- Consider what happens when operations occur in unexpected sequences
- Use atomic operations when possible in hot paths, but ensure proper synchronization everywhere
- Pay special attention to lifecycle management during shutdown phases - ensure all components complete their work properly
- Ensure reference counting and resource accounting is watertight to prevent deadlocks during cleanup
- Do not commit changes that touch concurrency-sensitive code until a large batch of `TestBySimulation` runs is green under `-race`; small samples miss rare interleavings.  Set `-timeout` generously (a `-race` batch at high check counts takes minutes), as a too-tight timeout manifests as a false hang.
  - Run simulation batches alone: never alongside lint, `-race` package suites, or another batch. Under CPU load this machine clamps its clock, and a plan that is merely slow dumps exactly like a spin (one runnable goroutine, idle workers). Treat a one-runnable dump as unconfirmed until a loop diagnostic or a duration comparison confirms it.
  - Pair every batch with a same-day control on the unmodified baseline (a worktree) at the same configuration. Hang rates drift with the environment; only a control run the same day makes a difference attributable to the change.
  - Pass `-sim.sequence=<value>` on every simulation run and record the seed with the result. The test prints it to stderr up front and a hung plan's seed appears in the timeout dump's `runPlan` frame; a plan re-runs alone with `-sim.plan=<seed>`.
  - Read the package name and the test count off a gate's output before recording it green. `go test` passes flags it does not recognize to the test binary and takes the package path only before them, so a misplaced `-sim.checks` runs the wrong package and reports "no tests to run" as a pass.
  - Exception — checkpoint commits on a development branch when the gate cannot bind: mid-refactor, the full-configuration gate may fail for reasons the change did not introduce (a known pre-existing hang family) or may be unable to pass until a later phase of the same agreed plan lands.  A checkpoint commit is then permitted, provided all three of the following hold: (1) baseline parity is demonstrated, not assumed — run the same configuration on the unmodified baseline (a worktree control) and confirm it fails the same way, and investigate before concluding when the failure mode differs; (2) every gate that can bind is green — package suites under `-race`, and `TestBySimulation` `-race` batches at a configuration both trees pass (e.g. `-short`); (3) the unbound obligation is recorded in `WORKING_NOTES.md` with the evidence, so it is re-armed deliberately rather than dropped — the full gate still binds before the phase that makes it satisfiable is called done, and always before merge.

## Build/Test/Source Control Commands

### Code Quality & Validation
- Use `goimports` to fix up imports
- Use `go vet ./...` to verify code correctness instead of running a build with `go build` unless you really need the executable(s)
- Use `.githooks/pre-commit` to run pre-commit checks before attempting a commit; pay attention to its return code and realize that it may make modifications that mean files must be (re-)staged.

### Testing
- Run all tests in short mode for general functional validation: `go test -short ./...` as tests may take several minutes to run without `-short`
- Use `go test -run '^TestOrExampleName$' ./...` with or without `-short` to run a specific test or example
- Use `go test -coverprofile coverage.out -coverpkg ./...` with or without `-short` to calculate test coverage
- Use `go test -race` to engage the race detector, which will slow execution time but detect at least egregious cross-thread data access problems.
- Remember that `go test` will usually output nothing upon success. To force it to generate output for all tests run use `-v`. Also pay attention to the exit code.

### Benchmarking
- When running benchmarks, always set bash timeout greater than the expected duration to account for overhead (including warmup)
- See `BENCHMARKING.md` for comprehensive guidance on running benchmarks and analyzing results

### Git & Source Control
- Avoid adding unrelated untracked files to a commit.  Prefer `git add -u` over `git add .`, or better yet just stage files by naming them explicitly.
- Always verify git commit success by checking the command output. Pre-commit hooks can fail silently or make formatting changes that prevent the commit. Look for error output, and if the pre-commit hook runs `git status --porcelain -uno | grep '^[^ ][^ ]'` and finds modified files, the commit failed. You must stage any hook-generated changes and retry the commit.

## Code Style

### Process & Tooling
- See .githooks/pre-commit for expectations of code ready to review
- See .github/workflows/ci.yml and its dependencies for full build and test expectations
- See .github/workflows/release.yml and its dependencies for release expectations
- Update CHANGELOG.md according to the instructions and references in its preamble

### Code Quality & Go Best Practices
- Expect and produce idiomatic Go code and documentation
- Diverge from well-known Go best practices only after thinking hard about alternatives and documenting your reasoning
- Handle errors explicitly - don't ignore them
- Use the context package properly, especially to enable cancellation where appropriate

### Formatting & File Organization
- Ensure that all files include the same copyright header
- Ensure that each text file ends in a newline unless it's important that it does not  
- Organize the contents of files so that they read whole-to-part, top-to-bottom, as a narrative story insofar as possible

### Naming & Comments
- Choose names that ensure that code is as self-documenting as possible
- Field and method naming should clearly indicate purpose
- Use meaningful types for enum-like constants
- Prefer literal, everyday verbs over relation or math words; name methods so that call sites read as prose with the receiver as the grammatical subject
- Do not add qualifier suffixes (e.g. `Locked`) to method names unless disambiguating a real sibling; document the contract (locking or otherwise) in the doc comment instead
- Do not add type suffixes to variable names whose role is already clear
- Keep naming consistent across the project: reuse established metaphors, keep family identifiers recognizable, and choose abbreviations that remain distinguishable from one another
- When terminology is retired, replace it completely; do not leave obsolete terms alive in names, comments, or documentation
- Include doc comments for exported types and functions
- Include doc comments for non-exported types and functions if there are non-evident details the reader should know
- Include doc comment text to explain non-evident contractual requirements or behaviors of which the user should be aware
- Add comment text to code when there are non-evident details of which the reader should be aware
- Remove and do not add comment text that repeats what the code itself already says effectively
- Remove and do not add comment text that narrates changes or compares to past states
- Remove and do not add comment text that declares points of use; these forward references go stale quickly
- Comments must be minimal and concise; they should reduce cognitive overhead and contextual burden, not increase them

### Design & Safety
- Focus not only on achieving intended functionality and behavior but also on making non-intended functionality and behavior impossible
- Validate user inputs explicitly if invalid inputs could cause delayed or difficult-to-understand errors, outputs, or behaviors
- Do not assume the shape or characteristics of use cases; achieve generality in the design itself rather than by adding configuration parameters
- Before introducing tuning or sizing controllers, hunt for the accidental coupling that makes the resource expensive and dissolve it instead
- Create durable solutions to general problems rather than good-enough-for-now solutions or independent solution variants
- APIs that take a callback accept an interface, not a function value, unless the callback is guaranteed to be called only before the API returns and will not escape to the heap. With an interface, a caller's object then satisfies it directly, where a function value (often a method value) escapes and allocates. A constructor that wraps a function to satisfy the interface, or an alternate method that takes the function directly, is optional
- When a codified pattern applies, use it (extending it if needed) rather than duplicating its function; when a previously used but uncodified pattern applies, consider codifying it
- Treat tail latency (p99/max) as the primary performance signal, throughput as secondary, and median latency as a curiosity; see `BENCHMARKING.md` for measurement methodology

### Refactoring & API Evolution
- In unreleased code, land end-state APIs first and update all call sites up front, even if behavior lags; never carry compatibility layers, aliases, or bridge types into the end state
- For large refactors, gut internals to vestigial no-ops while keeping signatures, land green, then strip dead types and parameters as a later mechanical pass; wrestle one seam at a time
- Sequence large refactors into independently buildable and testable checkpoints; commit at stable states

### Testing Standards
- Black-box testing strongly preferred.  Put tests in `_test` packages and put test-only exports in `export_test.go`.  Test user-visible behaviors, not internal implementation details.  If internal implementation details are complex enough to warrant direct tests, that's an indication that a refactor is in order either to simplify the implementation directly or to abstract a coherent underlying capability into its own standalone (probably internal) package.
- Test edge cases involving concurrency limits
- Ensure deterministic behavior in tests
- Test for deadlocks by running with minimal concurrency limits (especially low values like 1-3)
- Verify cancellation and cleanup work properly
- Use `pgregory.net/rapid` to create robust property tests
- A pin counts only after a red run: before recording a regression test green, remove the fix or the site it pins and show the test fail. A pin whose scenario resolves on a path other than the one it names passes without exercising it.
- When testing performance changes, use consistent benchmark environments and compare normalized results
- Test that pools and goroutine management scale down to zero when idle
- Use `require` package for test assertions, usually by instantiating a `chk` variable with `require.New` 

## Documentation Style
- Use plain language; avoid jargon and academic or technical shorthand
- Write for readers who are experts in their own domain (the use case) but not the specific concepts, usage, or implementation domain of this codebase.
- Focus documentation on teaching concepts and details that readers need to understand to use, modify, or extend the code easily and effectively.
- Documentation is not for highlighting accomplishments.
- Documentation must not make unsubstantiated claims.
- Benchmark results and other empirical evidence should be used to support or refute that a design or implementation solves a stated problem.
- Design documents should be mostly prose but still include key diagrams, small code blocks, and structured lists where they help with clarity or pedagogy.
- Make sure that any tunable parameters are referred to as such and avoid implying that any concrete values provided as examples are dictated by the design.
- Always include discussion of rejected alternatives.
- Tell the story, don't list features: Design docs should narrate why a component exists, what problem it solves, and how it fits into the broader architecture. Avoid feature lists or API documentation—focus on the conceptual story.
- Ground documentation in actual code and constraints: Base explanations on what actually exists in the codebase and the real constraints that shaped the design. Don't invent hypothetical alternatives unless they were genuinely considered. Refer to specific files, functions, and code patterns when explaining how something works.
- Respect architectural uniqueness: PSG doesn't follow standard patterns (like traditional queuing systems). Design docs should explain how PSG's unique approach (notification conservation, structured concurrency constraints, etc.) shapes the solutions. Don't force conventional explanations onto unconventional architectures.
- Connect to broader principles: Show how individual components serve PSG's fundamental goals (deadlock prevention, notification conservation, performance). Explain how architectural constraints enable the solutions rather than limit them.
- Focus on integration patterns: Emphasize how components integrate with existing PSG infrastructure rather than standing alone. Show how new solutions leverage existing patterns (like Waiters, context hierarchy, atomic coordination) rather than inventing new coordination mechanisms.

## Tracing Guidelines

PSG-Go uses comprehensive tracing instrumentation controlled by the `PSGTRACEINTERNALS` environment variable. Follow these principles when adding or maintaining tracing code:

### Essential Tracing Patterns to Include
- **Select branch logging**: Always log which branch of a select statement was taken, as this cannot be easily inferred and is crucial for debugging concurrent behavior
- **Channel pointer correlation**: Log when channels are actually used (not just when they participate in a select) - the pointer values help correlate channel usage across goroutines  
- **Async workflow correlation**: Use `workID` logging to correlate related work across scatter/gather lifecycles and async boundaries
- **Cross-system coordination**: Log handoffs between different subsystems (task pools, combiner pools, etc.)
- **Component relationship tracking**: In New/Init functions, log pointers to the created object and its key internal components to establish debugging relationships
- **Object method tracking**: From tracked methods, log the pointer to the object being operated on to maintain object correlation throughout its lifecycle

### Tracing Patterns to Avoid
- **Method entry/exit redundancy**: Avoid "calling X" / "called X" logs when the called method handles its own tracing appropriately
- **State change echoing**: Avoid logs that merely echo state changes already logged by the underlying operations
- **StartTask usage**: Avoid `trace.StartTask` due to context-creation overhead - use `workID` correlation instead for tracking async work
- **Context propagation for tracing**: Avoid propagating contexts solely for tracing purposes

### Standard Tracing Structure
Use this consistent pattern throughout the codebase:
```go
func NewComponent() *Component {
    traceRegion := "NewComponent"
    defer trace.StartRegion(ctx, traceRegion).End()
    c := &Component{...}
    trace.Logf(ctx, traceRegion, "Component=%p, internalQueue=%p, state=%p", 
        c, &c.internalQueue, &c.state)
    return c
}

func (c *Component) MyMethod() {
    traceRegion := "Component.MyMethod"
    defer trace.StartRegion(ctx, traceRegion).End()
    trace.Logf(ctx, traceRegion, "Component=%p", c)
    
    // For nested functions/closures:
    innerFn := func() {
        traceRegion := traceRegion + ".innerFn" 
        defer trace.StartRegion(ctx, traceRegion).End()
        // ...
    }
}
```

### Guarding Argument Boxing
- Wrap every `trace.Logf` whose arguments include a non-pointer value (an integer, a bool, a struct) in `if trace.IsEnabled() { ... }`. Converting such a value to `any` allocates before `Logf` can check the filter, so an unguarded call pays that allocation on every execution even with tracing off; the allocation shows up in benchmarks and assessments, including those of test and simulation code. Pointer, string, and error arguments do not allocate, so a call with only those needs no guard.
- Never use `trace.IsEnabled` as the filter itself: it only skips argument construction on the fully-disabled fast path, and `Logf` still applies the category filter.

### Context Usage in Tracing
- Use `context.Background()` for tracing when a context is not available - tracing should not require context propagation
- Prefer passed contexts when available, but don't propagate contexts solely for tracing purposes

### When to Use StartRegion
- Use `StartRegion` for significant logical boundaries and entry points
- Avoid `StartRegion` for simple helper functions called in predictable patterns where the calling context already provides sufficient tracing coverage
