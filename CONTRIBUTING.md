# Contributing

Thanks for helping with cicoria. Bug reports, fixes, docs and new agent integrations are all welcome.

## Before you start

- **A bug:** open an issue with the version (`cicoria -version`), your system, the agent, and the steps that show it. A security problem goes through [SECURITY.md](SECURITY.md) instead.
- **A small fix:** open a pull request directly.
- **A new feature, or a change to how one behaves:** open an issue first, and agree the plan before you write code. This saves you work on something that does not fit.

## What fits

cicoria is a cockpit for the person directing the agents. A change fits when it helps you direct them, oversee them, or know where to look. These do not fit:

- Work an agent can be asked to do, such as commits, undo, merges or reviews.
- Terminal multiplexer features: panes, windows, scrollback, copy mode.
- Anything that sends a message to an agent without the user asking.
- Reading or writing the files an agent keeps for itself, such as its settings, sessions or logs. cicoria learns about an agent only through its hooks, flags, environment, MCP server and the Agent Client Protocol.

[AGENTS.md](AGENTS.md) has the full rules. They apply to people as much as to coding agents.

## Set up

You need Go (the version in `go.mod`) and `git`.

```sh
git clone https://github.com/henomis/cicoria
cd cicoria
make build      # build ./cicoria
make check      # formatting, vet and tests: run it before a commit
make lint       # golangci-lint, as the CI runs it
make help       # every target
```

Inside a cicoria session, use the `make` targets rather than plain `go test`. They unset the variables that would make the tests talk to the cicoria you are running.

The website lives in `web/` and is plain HTML, CSS and JavaScript. `make site` serves it on http://localhost:8000.

## Make the change

- Behaviour that an agent's hooks drive needs a case in `e2e_test.go`, with a fake agent that sends canned hook payloads.
- Every `.go` file carries the Apache license header. `make license` adds it; it needs [addlicense](https://github.com/google/addlicense).
- Use `git` for every git query. Do not add a git library.
- When a simple solution has a known limit, say so in a comment: `shortcut: <the limit>, <when to upgrade>`.
- When a key or a behaviour changes, change `web/docs.html` and the in-app help (`ctrl+a ?`) together. Change the README only when the pitch, the install, the quick-start keys or the comparison change.
- Write user-facing text in plain, short English sentences that describe what the user sees and does.

## Add an agent

Each agent has an adapter in `internal/agent`. It says how to start the agent and what the agent reports, such as its status and its answer. Support what the agent offers through its own means, and let the rest fall back to what a generic agent gets. If the agent speaks the Agent Client Protocol, start from `acp.go`.

## Open the pull request

- Run `make check` and `make lint`, and say in the pull request what you tested by hand.
- Keep one change per pull request.
- If you used an AI coding tool, say so. You are responsible for every line: read it and test it before you send it.
- By sending a pull request, you agree that your work is licensed under the [Apache License 2.0](LICENSE).
