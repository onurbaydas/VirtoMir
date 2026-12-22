# Logs: VirtoMir with Loki, Graylog, Elasticsearch and friends

There are two logs.

## The activity log: who did what

VirtoMir sends it itself, no agent needed. **Activity → Forward the log…** takes:

| Send to | Address | What arrives |
|---|---|---|
| Syslog / SIEM | `udp://`, `tcp://` or `tls://host:514` | RFC 5424 with structured data |
| Graylog | `udp://`, `tcp://` or `tls://host:12201` | GELF 1.1; fields `_user`, `_action`, `_machine`, `_status`, … |
| Grafana Loki | `https://host:3100` | JSON lines with the labels `job`, `host`, `user`, `action`, `machine` |
| Elasticsearch / OpenSearch | `https://host:9200` | the bulk API; an index template sets the field types |

`action` is short and has few values (`domains.start`, `networks.delete`), so it is safe as a
label. Some LogQL to start with:

```logql
{job="virtomir", action="domains.delete"} | json | line_format "{{.user}} deleted {{.machine}}"
sum by (user) (count_over_time({job="virtomir"} | json | ok="false" [1h]))
```

A failed delivery shows in the same dialog. Entries are not sent again later; the full log
stays on the host (`activity.jsonl` in `-state-dir`).

## The daemon's own log

`virtomird` logs to journald. With `-log-format json` every line is one JSON object
(`time`, `level`, `msg` and the values), so a shipper can parse it without patterns. Set it
in `/etc/default/virtomird` (Debian, Ubuntu) or `/etc/sysconfig/virtomird` (Fedora, RHEL).

- [`vector.yaml`](vector.yaml) for Vector
- [`fluent-bit.conf`](fluent-bit.conf) for Fluent Bit
