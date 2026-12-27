# AGENTS.md

Rules for any coding agent that works on cicoria. Read them before you change cicoria. The README is the full user manual.

## What cicoria is

- cicoria is an interface for the user, not an orchestrator. An agent gets only what the user writes or queues, or what the user tells another agent to send.
- cicoria is a cockpit, not a toolbox. Do not rebuild work an agent can be asked to do, such as commits, checkpoints, undo, merges or reviews. A feature helps the user direct the agents, oversee them, and know where to look. cicoria is not a terminal multiplexer: do not present it as one. Keep-alive keeps one cicoria alive when its terminal goes away, and a server runs the agents with no terminal at all; nothing else a multiplexer does, such as panes, windows, scrollback or copy mode, may be added to it.

## Learn about an agent only through what it offers

cicoria learns what an agent does only through the means the agent offers for that: hooks, command-line flags, environment variables, the MCP server it is launched with, and the Agent Client Protocol (ACP) when it speaks it.

- Do not read or write the files an agent keeps for itself: settings, sessions, transcripts, logs, caches, credentials or status files. This holds in the home directory (for example `~/.claude`, `~/.codex`, `~/.copilot`) and in the project (for example `.claude/`, `.grok/`, `.qwen/`).
- Do not write hook or settings files into the user's project, or into its `.git` (`.git/info/exclude` included), to make an agent load them.
- Give hooks and the MCP server to the one process cicoria starts, through the agent's own flags or environment. Claude's `--settings` is an example.
- When an agent offers no such means for something, cicoria does without it. A generic agent has no hooks, and its status is guessed from terminal activity. Do not work around a missing means.
- What cicoria must remember, such as the conversation a session resumes, it keeps in its own state under `$XDG_STATE_HOME`.
- Each adapter says what its agent reports, such as its status and its answer. A feature that depends on that works only for agents that report it themselves: sending the next queued message on its own, being asked a question by another agent, warning before quitting with agents at work. A status guessed from terminal output never counts for these.

Why: the files an agent keeps are its own. Their place and format change between versions without notice, and cicoria breaks when they do. The user's home directory and project belong to the user, not to cicoria.

## Never act in the user's place

- cicoria never sends a message by itself. A queue restored when cicoria opens waits, paused, until the user lets it go. A queued message goes out on its own only to an agent that says itself that it is idle.
- `cicoria hook` must never fail or block the agent. It always succeeds, reads a bounded payload, and does nothing outside a cicoria session.
- A message or question from one agent to another is refused when it goes to the sender itself, to a shell, or is empty. A question is refused when the agent asked does not report its answer. Every message between agents is shown to the user.
- What the user writes on the hold screen is never sent to an agent and never kept.

## Never lose the user's work

- A worktree is not removed while it has changes that are not committed, commits on no branch, files that cannot be deleted, or a session working in it. The user is told why it is kept.
- The event ledger is append-only. Only compaction shortens it.

## Servers

- cicoria opens no network port for a server. It listens on a Unix socket of mode 0600, and the user's own command, such as `ssh`, carries the connection.
- One PC is connected at a time. Nothing that a PC sent is begun after another took its place.
- The directory of a session of a server is no path of this PC: it never reaches git, `os` or `exec` here. The server reads and changes its own files.
- Every check before a worktree is removed runs on the server, and again when the user has answered. Of the work git knows of, only what the user was shown may be lost.
- The log of a server never holds what the user or an agent wrote, such as a message, a prompt, an answer or a note: others read it.
- Nobody is at a server: nothing there waits for an answer. What would ask is refused, or its answer comes with the request.

## Web cockpit

- Every request needs the session token. The page holds nothing without it.
- A session shared to watch lets the page only watch it and queue messages. Keys stay with the terminal.
- Design the page from what the user needs to do there: answer the agent's question, see what the agent does now. Do not carry terminal habits into it, such as a keypad of y/n, digits and arrows, or raw keys.

## Numbers shown to the user

- Every threshold of the load meter and the health view cites a source, or is called a guess. The README shows how each is worked out.

## Code

- Run `git` for every git query. Do not add a git library.
- Mark a known limit of a simple solution with a comment: `shortcut: <the limit>, <when to upgrade>`.
- Every `.go` file carries the Apache license header. `make license` adds it.

## Tests

- Behaviour that an agent's hooks drive needs a case in `e2e_test.go`, with a fake agent that sends canned hook payloads.
- Run `make check` before a commit. Run the full `go test ./...`, end-to-end tests included, before a release tag.
- Inside a cicoria session, use the Makefile targets: they unset `CICORIA_SOCK` and `CICORIA_SESSION`, so the tests do not talk to the cicoria that is running.

## User-facing text

- Write plain, short English sentences that describe what the user sees and does. This holds for the README, the help, the status line and the docs.
- When a key or a behaviour changes, change the README, `web/docs.html` and the in-app help (`ctrl+a ?`) together.

## How to work

- For a change to a feature or to how it behaves, agree the plan with the maintainer before writing code.
- When a feature works only for some agents (Claude Code, Codex CLI, Copilot CLI, generic), do not decide alone. Ask the maintainer first. The usual answer: support it where the agent offers the means, and give the other agents a fallback.
- Never run `rm -rf` on a path built from a shell variable.
