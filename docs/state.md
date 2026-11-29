# State and context persistence

When `state.data_dir` is set, conversation and rules persist across restarts using SQLite (`state.db`). The app uses the **pure-Go** driver [modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite), so no system SQLite library is required — it's a normal Go dependency and is compiled into the binary.

**General** rules (shared) and **per-actor** rules (per user) are stored as memories so multiple users get shared context plus their own. The LLM receives:

- **General context** — config rules, general stored rules, tools
- **User/actor context** — that actor's stored rules
- **Session** — conversation history

Sessions are one per channel/conversation or thread. A conversation that nears a model's input budget is **compacted**: the model writes a summary, stored as one message, and later requests carry it in place of the messages before it, so token usage stays bounded (see [Long conversations](configuration.md#long-conversations)).

```
User message ──▶ Pre-hooks (Lua / Go / small LLM) ──▶ Agent loop (main LLM) ──▶ Post-hooks (Lua / Go) ──▶ Response
                  │  zero tokens for rules                                         │  enforce vocabulary
                  │  cheap tokens for small LLM                                    │  compliance, transform
                  │  full power via gRPC plugins
```

See [docs/design/channels.md](design/channels.md) (State and memory) and `config.example.yaml` (`state.session`) for details.
