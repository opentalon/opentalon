# Guide: system prompts (`internal/prompts/`)

Prompt text drives every model call in the host. VCR rules:
[`docs/vcr-cassettes.md`](../vcr-cassettes.md).

## Prompts are embedded `.txt` files

Add prompt text as `internal/prompts/<name>.txt` and expose it from
`prompts.go` with `//go:embed <name>.txt` on an unexported `...Raw` var plus a
`strings.TrimRight(raw, "\n")` export. Never build a prompt as a Go string
literal, and never paste prompt text at a call site.

> **Gotcha**: `fmt.Sprintf("You are a helpful assistant...")` inside
> `internal/orchestrator/`. The prompt is then invisible to `Hash()`, not
> overridable from config, and outside the review path.

## Every exported prompt has a `promptSetters` entry

`ApplyOverrides` only knows the names listed in `promptSetters`, and the name is
the `.txt` filename without the extension. A prompt with an export but no setter
is silently ignored when a deployment sets it in config.

> **Gotcha**: adding `//go:embed orchestrator_reminder.txt` + `OrchestratorReminder`
> and forgetting the `"orchestrator_reminder"` key in `promptSetters`.
> `ApplyOverrides` then reports the key as `unknown` instead of applying it.

## Match the setter's post-processing

`promptSetters` mirrors what the embedded default gets: raw for preambles,
`TrimRight(…, "\n")` for text the caller concatenates, `splitLines` for the
`rules_*.txt` files that become `[]string`. A setter with different
post-processing makes config text behave differently from the default.

> **Gotcha**: `"rules_default": func(s string) { DefaultRules = []string{s} }`
> — one long rule instead of one rule per line.

## A value inside a prompt is a named placeholder

A prompt that carries a value holds a `{{name}}` placeholder, and the caller
fills it with `strings.ReplaceAll`, never with a `fmt` verb: an override may be
empty or contain `%`. `confirmation_subagent_task.txt` holds `{{task}}`, which
`narrateConfirmation` replaces with the sub-agent's task;
`orchestrator_compaction.txt` holds `{{words}}`,
`orchestrator_compaction_tools.txt` holds `{{tools}}`,
`orchestrator_output_format.txt` holds `{{format}}`,
`orchestrator_tool_catalog.txt` holds `{{load_tools}}`,
`confirmation_hint.txt` holds `{{hint}}`, `tool_call_repair_request.txt` holds
`{{tool}}`, `{{args}}` and `{{error}}`, and `tool_call_repair_approved.txt`
holds `{{prompt}}`.

An override that leaves out a placeholder of the built-in prompt is applied as
written, so the value the placeholder carries is left out of the prompt: an
`orchestrator_output_format` without `{{format}}` no longer names the channel's
format. Startup logs a warning that names each such override and the
placeholders it lacks (`MissingPlaceholders`); an empty override, which removes
the prompt, is not reported.

## A prompt edit is a behaviour change

`Hash()` is the sha256 of every embedded `.txt`, sorted by filename, including
the filename and its content. Every cassette stores that digest, so any prompt
edit makes every cassette stale, also an edit to a prompt no replay sends.
Re-record them all in the same PR; `docs/vcr-cassettes.md` has the commands.

> **Gotcha**: fixing a typo in `orchestrator_preamble.txt` and leaving the VCR
> jobs failing, or re-recording on a different branch so the cassette carries a
> digest that `master` no longer produces.

## Why four prompts are worded as they are

The reason is not in the prompt's own text, so an edit can undo it unnoticed.

| Prompt | What its wording protects |
|---|---|
| `orchestrator_empty_reply.txt` | It allows a plain answer: a model whose task is done must not be pushed into repeating a write. |
| `orchestrator_phantom_completion.txt` | It treats announcing a write as under way like reporting it done: the answer ends the turn, so both are false. |
| `load_tools_continue.txt` | It asks to carry out the whole request: told only to call the loaded tool next, a model stops one step later instead of finishing. |
| `confirmation_narrate.txt` | It names a single record's fields one by one: a count says nothing about values the user cannot see. |

## Advice

- Prefer one `.txt` per logical block over one giant preamble: a block that can
  be blanked from config (`ApplyOverrides` applies empty values, which is how a
  deployment drops a built-in block) is easier to reason about than a paragraph
  buried in a larger prompt.
- Prompt tweaks deserve a before/after example in the PR description; the diff
  alone does not show the behaviour change.

## Specs

### `internal/prompts/prompts.go`

- A new prompt has both a `//go:embed` var and a `promptSetters` entry keyed by
  the filename without `.txt`.
- The exported value is post-processed the same way as the other prompts of its
  kind (raw / trailing-newline-trimmed / line-split).
- `Hash()` needs no change: it reads the embed directory.

### `internal/prompts/prompts_test.go`

- `TestPromptSettersCoverAllEmbedded` already enforces both directions of the
  mapping (every embedded `.txt` has a setter, every setter has a `.txt`), so a
  half-added prompt fails `make test`.
- A prompt whose text is transformed needs an `ApplyOverrides` case proving the
  override is transformed the same way as the embedded default.
