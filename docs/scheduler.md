# Scheduler

OpenTalon includes a built-in scheduler for periodic background jobs. Jobs can be defined statically in `config.yaml` or, with `chat_tools: true`, **created dynamically through conversation** — the LLM proposes a schedule, the user confirms, and the job is persisted.

```mermaid
flowchart LR
    Scheduler["Scheduler (tick)"] --> Runner["Execute plugin action"]
    Runner --> Result["Result"]
    Result --> Notify["Notify channel (Slack, Teams, …)"]

    User["User via chat"] -->|"create / list / delete"| LLM
    LLM -->|"scheduler tool"| Scheduler
    Config["config.yaml"] -->|"static jobs"| Scheduler
```

## Example: Monitor GitHub and notify Slack

```yaml
scheduler:
  chat_tools: true
  approvers: ["ops@company.com"]
  max_jobs_per_user: 5
  jobs:
    - name: github-status
      interval: 10m
      action: github__check_status
      args:
        org: "opentalon"
      notify_channel: slack-ops
    - name: deploy-digest
      interval: 24h
      action: github__deployment_summary
      args:
        repo: "opentalon/opentalon"
      notify_channel: slack-engineering
```

Every 10 minutes, the `github` plugin checks the organization's status and posts results to the `slack-ops` channel. A daily deployment digest goes to `slack-engineering`.

## Action names

A job's `action` names a plugin action as `plugin__action`, the name the tool has for the LLM. The scheduler refuses any other form:

| Job | Action not in `plugin__action` form |
|---|---|
| Static (`scheduler.jobs`) | the start stops; the error names the job |
| Stored (`<data_dir>/scheduler/jobs.yaml`) | the start stops; the error names the job and the store, and the store stays as it is |
| New, created through conversation | refused; the error names the expected form |

A job whose action names a tool that is not registered stays registered; the missing tool shows up when the job runs. A stored one-shot whose time has passed is dropped from the store at the start; when the store cannot be written then, the start stops and the error names the store.

## Dynamic jobs via conversation

`chat_tools: true` offers the `scheduler` and `reminder` tools to the LLM and adds the scheduling rules to the prompt. It is off by default: the LLM is then offered neither tool, and the scheduler runs its static and stored jobs only. A stored reminder (a job whose action is `reminder__say`) is delivered either way: the `reminder` tool is always registered, and without `chat_tools` the LLM can neither see nor call it.

Users can then create jobs by talking to the LLM:

> **User:** _"Watch the opentalon/opentalon repo for failed CI runs and let me know in #builds"_
>
> **LLM:** _"I'll create a job that checks CI status every 20 minutes and notifies #builds. Should I go ahead?"_
>
> **User:** _"Yes, but check every 15m"_
>
> **LLM:** _"Done — created job `ci-watch-opentalon` running every 15m, notifying #builds."_

## Governance

- **Config-defined jobs are immutable** — users cannot modify or remove them through conversation
- **Approvers** — when configured, only designated users can create, update, or delete dynamic jobs
- **Per-user limits** — `max_jobs_per_user` prevents any single user from creating excessive jobs
- **Full CRUD** — list, pause, resume, update, and delete jobs through the LLM or directly via the scheduler API
