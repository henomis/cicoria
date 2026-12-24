# Security

## Report a vulnerability

Do not open a public issue for a security problem. Use GitHub's private report instead: on the [Security tab](https://github.com/henomis/cicoria/security) of the repository, choose **Report a vulnerability**. Only the maintainer sees it.

Say what you found, the version of cicoria (`cicoria -version`), your system, and the steps that show it. The fix is released first, then the report is made public, with credit to you unless you ask otherwise.

## Supported versions

Only the latest release gets security fixes. Running the install script again updates cicoria.

## Check a download

Each release file carries a build attestation: it shows the file was built by this repository's release workflow, from the tag of that release. To check one you downloaded, run:

```sh
gh attestation verify cicoria_Linux_x86_64.tar.gz --repo henomis/cicoria
```

## What to know before you use the web cockpit

The web cockpit (`ctrl+a v`) is off until you start it. While it runs:

- It listens on every address by default, so anyone on your network can reach the port. Set `web_address = "127.0.0.1:0"` to keep it to this machine, or a Tailscale address to keep it to your devices.
- Every request needs the token in the link. The token is new at each start and stops working when the cockpit stops. Anyone who has the link can do what the page can do until then, so do not share it. The browser that opened the link keeps the token until then: on a device that is not yours, stop the cockpit when you are done.
- It is plain HTTP unless you set `web_cert` and `web_key`. On a network you do not trust, set them, or use a VPN or `tailscale serve`.
- The page shows only the sessions you share. Sharing a session also shows its conversation from before you shared it, since cicoria started: up to 400 entries, with the prompts you typed in the terminal. A session shared to watch can be read and given queued messages, but not answered or interrupted. Its changes leave out the files git does not track yet, such as a new `.env`.

## What cicoria does not protect against

- cicoria runs agents with your user's rights. What an agent may do is set by the agent's own permissions, not by cicoria.
- Agents in different sessions can send each other messages through cicoria's MCP server. Every message is shown to you, and none goes to a shell.
- The files under `$XDG_STATE_HOME/cicoria` (or `~/.local/state/cicoria`) hold your sessions, queues and the event ledger. Their folders are open only to your user, but anything that runs as your user can read them.
