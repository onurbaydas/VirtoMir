# VirtoMir for AI assistants (MCP)

`virtomir mcp` is a server of the [Model Context Protocol](https://modelcontextprotocol.io/): an assistant that
speaks it can look at your machines, containers and servers and, if you allow it, do things with them. It is part of
[the command-line client](cli.md), runs on your own computer and talks to VirtoMir's API with a token of yours.
Nothing is sent anywhere else. It needs version 1.6 or newer of the client; the VirtoMir it talks to can be older.

## Set it up

1. Install the client: from the [releases](https://github.com/onurbaydas/VirtoMir/releases), or see
   [the ways to install it](cli.md#install).
2. In VirtoMir, make an API token (**Account → API tokens**). For looking only, use an account with the viewer role.
3. Connect once: `virtomir remote add lab https://hv-01:8420`.
4. Tell your assistant to start it. Most take this form:

```json
{
  "mcpServers": {
    "virtomir": {
      "command": "virtomir",
      "args": ["mcp"]
    }
  }
}
```

With several installations, choose one with `"args": ["--remote", "lab", "mcp"]`. Without a saved remote, set
`VIRTOMIR_URL`, `VIRTOMIR_TOKEN` and, for VirtoMir's own certificate, `VIRTOMIR_FINGERPRINT` in `env`.

As a container, without installing anything:

```json
{
  "mcpServers": {
    "virtomir": {
      "command": "docker",
      "args": ["run", "-i", "--rm", "-e", "VIRTOMIR_URL", "-e", "VIRTOMIR_TOKEN", "-e", "VIRTOMIR_FINGERPRINT",
               "ghcr.io/onurbaydas/virtomir-cli", "mcp"],
      "env": {
        "VIRTOMIR_URL": "https://hv-01:8420",
        "VIRTOMIR_TOKEN": "vmt_...",
        "VIRTOMIR_FINGERPRINT": "..."
      }
    }
  }
}
```

## What it may do

| Started with | Tools |
|---|---|
| nothing | look: machines, hosts, storage, networks, snapshots, backups, alerts, jobs, activity; services, updates, logs and containers of servers |
| `--allow-changes` | also start, stop and create machines, take snapshots and backups, move machines, control services and containers, install updates |
| `--allow-destructive` | also delete machines and snapshots, go back to a snapshot, cut the power, run a command as root on a server |

`VIRTOMIR_MCP_ALLOW=changes` or `destructive` does the same as the flags.

- **Tools that are not allowed do not exist** for the assistant, so it cannot be talked into using them.
- **The token decides last.** With a viewer's token nothing can be changed, whatever the flags say; a token can also
  be narrowed to single machines.
- Every tool says whether it only looks, changes or can destroy something, so your assistant can ask you first. Keep
  that question switched on for everything but looking.
- What it does is in VirtoMir's activity log, under the name of the token's owner.
- Machine names, logs and the output of commands come from your systems, and somebody else may have written them. The
  server tells the assistant to treat them as data. That lowers the risk of planted instructions; it does not remove
  it. This is the reason to give no more rights than the task needs.

## Examples

- "Which machines have had no backup this week?"
- "Is anything wrong on my servers? Look at the alerts and at failed services."
- "Take a snapshot of web-1, install its security updates and check that nginx still runs."

Work that takes longer than 45 seconds, such as a backup, goes on in VirtoMir; the assistant gets the job's ID and
asks how far it is.

## Details

The server speaks MCP 2026-07-28 and the versions with a handshake from 2024-11-05 to 2025-11-25, over standard input
and output. In the MCP registry it is `io.github.onurbaydas/virtomir`.
