# Example external provider

A tracker, an event source and a notifier that use JSON files. It is a separate module: Goblins does
not know about it, and runs it because an operator names its path. See
[external-providers.md](../../docs/external-providers.md).

```bash
go build -o file-provider .
```

`settings.file` is the file. Give notifications one of their own, as only one process may write to it.

```json
{
  "issues": [{
    "ref": {"container": "OPS", "id": "1"}, "title": "Add a thing", "body": "Please", "open": true,
    "author": {"id": "alice", "login": "alice", "type": "human"},
    "created_at": "2026-12-21T10:00:00Z", "updated_at": "2026-12-21T10:00:00Z"
  }],
  "permissions": {"alice": "write"}
}
```
