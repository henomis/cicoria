# cicoria

The cockpit for AI-first developers. Run Claude Code, Codex, Copilot and more in one terminal, with every agent in view and your attention where it counts.

[![A recorded cicoria session: Claude Code writes a Go HTTP server while a README waits in the queue, a second session gets a git worktree of its own and writes a Makefile there, both are shown in a split pane, a note on the diff asks the first one for a new endpoint, and the second commits on a branch and its worktree is removed](assets/demo.gif)](https://simonevellei.com/cicoria/demo.mp4)

Supervising several agents tires you in a way of its own. cicoria shows how much: a load meter under the files turns yellow, then red, when you switch between sessions too often or run four or more agents at once. The health view shows what raised it and what lowers it. [The guide](https://simonevellei.com/cicoria/docs.html#health) gives the source of each threshold, or calls it a guess. A hold pauses everything for a real break.

## What it does

- **Runs the agents you already use**, each in a terminal pane. Claude Code, Codex CLI, Copilot CLI and Grok CLI run in their own interface and report their status through hooks. For [ACP agents](https://simonevellei.com/cicoria/docs.html#acp), cicoria draws the chat and the protocol reports the status. For any other agent, status is guessed from terminal activity.
- **Shows who needs you**: working, needs input, or finished while you were elsewhere. One key jumps to the next session that waits, and a notification tells you when one starts waiting.
- **Lets you review and comment**: diffs open full screen, you write notes on lines, and the notes go back to the agent as one message.
- **Keeps agents apart**: a session gets a git worktree of its own when another one already works in its directory.
- **Queues messages** and sends each one when the agent ends its turn. One session can ask another a question and get the answer back, unless the other agent does not report its answers, as Copilot CLI does not.
- **Follows you on your phone**: a web cockpit, when you turn it on, shows the sessions that need you and takes your answers. With [keep-alive](https://simonevellei.com/cicoria/docs.html#keep), cicoria keeps running when its terminal closes.

cicoria is an interface for you, not an orchestrator. Every message an agent gets is one you write or queue, or one another agent sends when you tell it to.

## Install

```sh
curl -fsSL https://simonevellei.com/cicoria/install.sh | sh
```

The [script](web/install.sh) downloads the latest [release](https://github.com/henomis/cicoria/releases) for your system, checks it against the checksums of the release and puts `cicoria` in `~/.local/bin`. Running it again updates cicoria. You can also build it with Go 1.26 or later: `go install github.com/henomis/cicoria@latest`.

You need:

- Linux or macOS. The tests run on both.
- `git`.
- The agents you want to run: `claude` (the default), `codex`, `copilot`, `grok`, or any other command line.

On Windows, cicoria runs in [WSL2](https://learn.microsoft.com/windows/wsl/) with the Linux build. Install it, `git` and the agents inside the distribution, and keep the project in its file system, not under `/mnt/c`, where git is slow.

## Quick start

```sh
cd your-project && cicoria
```

One session starts with the default agent. Everything you type goes to it. To talk to cicoria instead, press `ctrl+a`, then a key:

| Key | What it does |
|---|---|
| `c` | New session: pick the agent, its directory and a name |
| `a` | Go to the next session that needs input |
| `1`-`9`, `n`, `p` | Go to a session |
| `d` | Open the diff of the selected file; there `c` writes a note and `t` sends the notes |
| `m` | Queue a message for the agent |
| `y` | Health: what is behind the load meter |
| `z` | Hold: pause queues, notifications and the web cockpit for a break |
| `space` | Command palette: every command, by name |
| `?` | Help: every key |
| `q` | Quit |

The first time a Codex CLI session starts, Codex asks you to trust the hooks cicoria gives it: pick "Trust all and continue".

## Why not tmux, or another agent manager?

cicoria is a cockpit for agents: it knows which one waits for you, what each one changed, and how much supervising costs you. It does not replace tmux: you can run cicoria inside it. cicoria learns what an agent does only through what that agent offers, such as hooks, and never reads or writes the files an agent keeps for itself. It never sends a message in your place.

## Documentation

- The full guide: <https://simonevellei.com/cicoria/docs.html>
- [Security policy](SECURITY.md)
- [How to contribute](CONTRIBUTING.md)
- [License](LICENSE)

If cicoria helps you, please give it a star on GitHub.

## Develop

```sh
git clone https://github.com/henomis/cicoria
cd cicoria
make build      # build ./cicoria
make check      # formatting, vet and tests: run it before a commit
make lint       # golangci-lint, as the CI runs it
make help       # every target
```

[CONTRIBUTING.md](CONTRIBUTING.md) has the rest.
