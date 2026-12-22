# The backup API

For those who write backup software: how to read a machine's disks from VirtoMir, only what
changed since the last time if you like, and how to bring a machine back. It is plain HTTPS and
JSON. Users of a finished product look at [backup-products.md](backup-products.md) instead.

Everything is also in the machine-readable description of the API (`GET /api/v1/openapi.json`).

## Sign in

An administrator creates a token on the **Backups** page (*Other backup software*), or with
`POST /api/v1/tokens {"name": "acme-backup", "role": "backup"}`. It may use what this page
describes, and list the names of machines, pools and networks; nothing else. Send it as
`Authorization: Bearer vmt_…`. The token's name identifies your product: checkpoints belong to it.

In a cluster, put `/api/v1/hosts/<host id>/…` in front of a path for a machine of another member;
`GET /api/v1/hosts/<host id>/domains` lists that host's machines. The address bar shows the ID when you open
that host in the UI.

## Back up

```
POST /api/v1/domains/{uuid}/backup-sessions        {"from": "<checkpoint of last time>"}
```

`from` is optional. The answer holds the session's `id` and:

| Field | Meaning |
| --- | --- |
| `disks` | `target` (vda) and `sizeBytes` of each disk |
| `domainXml` | the machine's definition; store it, a restore needs it |
| `incremental` | the extents list only what changed since `from`. **Always check it**: when the record of changes is gone, everything has to be read, and `fullReason` says why |
| `checkpoint` | pass this as `from` next time. Missing when the machine is off or has disks that are not qcow2 (`checkpointNote`); then keep using the old one |
| `consistency` | `frozen`: the guest agent paused the file systems; `crash`: like after a power cut |

The disks show the moment the session began, while the machine goes on running. For each disk:

```
GET /api/v1/domains/{uuid}/backup-sessions/{id}/disks/{target}/extents?offset=0
→ {"extents": [{"offset": 0, "length": 1048576}, {"offset": 1048576, "length": 65536, "zero": true}], "next": 8589934592}

GET /api/v1/domains/{uuid}/backup-sessions/{id}/disks/{target}/data
Range: bytes=0-1048575
```

- Go on with `?offset=<next>` until `next` is missing.
- `zero` parts read as zeros. Record them, but do not fetch them.
- What an incremental session does not list has not changed.

```
DELETE /api/v1/domains/{uuid}/backup-sessions/{id}?result=ok
```

`result=ok` (the default) says that you have **stored** everything: your older checkpoints go. With
`result=failed` the new checkpoint goes and the old one stays, so the next session can start from it.

A session ends by itself, as failed, 30 minutes after the last request. While it is open the
machine cannot be moved, cloned or deleted, and one that is off cannot be started. What the guest
overwrites meanwhile is kept next to its disks, so do not leave a session open for days.

`GET /api/v1/domains/{uuid}/checkpoints` lists the checkpoints of all clients, and
`DELETE …/checkpoints/{name}` removes one: do that when a machine leaves your product.

## Restore

A restore makes a new machine; it never writes into an existing one.

```
POST /api/v1/restore-sessions
{"domainXml": "…", "disks": [{"target": "vda", "sizeBytes": 42949672960}], "pool": "default",
 "name": "web-01-restored", "networks": {"network:lan": "bridge:br0"}, "keepIdentity": false}
```

`pool` and `networks` are this host's (`GET /api/v1/storage/pools`, `GET /api/v1/networks`). A network
that exists by the same name needs no entry; `none` leaves the adapter out. `keepIdentity` keeps the
machine's UUID and MAC addresses, for when the original is gone.

The new disks are empty: they read as zeros. Write the pieces in any order, the full backup first,
then the incremental ones:

```
PUT /api/v1/restore-sessions/{id}/disks/{target}/data
Content-Range: bytes 0-1048575/*

POST /api/v1/restore-sessions/{id}/disks/{target}/zero   {"offset": 1048576, "length": 65536}
```

The zeros of an incremental backup matter: they replace what the full one wrote there. Then

```
POST /api/v1/restore-sessions/{id}/finish    → {"uuid": "…", "name": "web-01-restored", "notes": ["…"]}
DELETE /api/v1/restore-sessions/{id}         gives up and deletes the disks
```

The machine is not started. `notes` say what did not come along: passed-through devices, shared
folders and other things of the old host. The contents of a TPM and the UEFI boot entries are not part
of this API; VirtoMir's own backups and [machine archives](machine-archive.md) have them.

## Limits

- Containers have no backup sessions, only VirtoMir's own backups.
- One session per machine at a time, and none while VirtoMir backs the machine up: you get `409`. Try later.
- Requests to one disk are answered one after the other; read several disks in parallel for speed.
- Errors are `{"error": "…"}` with a sentence for people. `422` is a mistake in the request, `409` a
  machine that is busy, `404` a session that ended.
- `contrib/bareos/BareosFdPluginVirtoMir.py` is a complete client in 400 lines of Python.
