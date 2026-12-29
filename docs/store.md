# Artifacts and recovery

The hub daemon opens `~/.local/share/lynk/artifacts` directly. Move the whole folder only while the old writer is stopped. It contains `artifacts.db`, the object tree, a lock, a search index and generated views. The last two can be rebuilt. The original schema, identifiers, hashes and version numbers stay in place. A machine needs the network key to use the daemon. The page checks Tailscale access and supplies the verified login. All devices have the same access.

## Publishing

```sh
lynk artifact publish report.md --from input.csv --recipe "Run make report"
lynk artifact show LINK
lynk artifact read LINK
lynk artifact diff LINK --since 1
lynk artifact publish report.md --to LINK/v/1 --from input.csv --note "Corrected totals"
```

A folder opens at index.html, index.md or README.md when present. A single page can bring nearby files it references. Hidden files, key files and symlinks are skipped in folders. Publishing scans file contents and recipes before uploading. Review what you publish. Detection cannot recognize every secret.

The client hashes each file, asks which objects are missing and uploads only those. A retry reuses the request ID. The store checks each hash and records the version and its audit entry together. A stale base returns HTTP 409 with `latest`. The limits are 5,000 files per version, 5 GiB per file, 50 GiB for stored objects and 5 GiB of free disk space.

Links follow the newest version. Append `/v/N` to pin one. A rollback makes a new version. New links expire after 7 days by default. Use `--days N` to choose another interval or `--keep` to prevent expiry. Each new version restarts the link's saved interval. Existing links keep their settings.

Expiry and `lynk artifact rm` move artifacts to the trash for up to 30 days. Use `lynk artifact restore LINK` to bring one back. Restored links get at least 7 days. Longer intervals and `--keep` still apply.

If the hub falls below 5 GiB free or needs room under the 50 GiB limit, it permanently deletes the oldest trash that can free space first. It stops as soon as there's enough room. Permanent deletion removes unshared bytes and generated files. Previous backups can retain them for up to 30 days.

The daemon checks local source files every five minutes. Linked artifacts change as soon as a newer version appears. Web addresses document the source and are never fetched. The hub records a pending assignment before delivery and retries the same machine after an outage. The destination records a receipt and tries the original T3 thread before starting another. Use `lynk artifact asks` to see open work.

## Page routes

Mount the API on the page origin. Use the page's own Origin and `X-Lynk: 1` for writes. Only the trusted page should set `Tailscale-User-Login`. The peer prefix is `/artifact`. Errors carry `error` and sometimes `latest` or `missing`.

| Route | Request and response |
| --- | --- |
| GET /a/ID and /a/ID/v/N | Browser route. Forward program requests for Markdown or JSON. |
| GET /o/ID and /e/ID, optionally /v/N | Full window and chat frame |
| GET /api/artifacts | Query find, limit, offset, trashed=1, stage=1. Returns artifacts, total and only_some_words. |
| GET /api/artifacts/ID | Query version. Returns the item and versions. |
| GET /api/artifacts/ID/view or /api/artifacts/ID/versions/N/view | Query file and look=1. Returns id, title, link, latest, version, seen, outdated, by, created_at, recipe, files, sources, versions, asks and stage. |
| GET /api/artifacts/ID/versions/N/changes | Query file and since. Returns clean, marked, since, before, files, what or say. |
| GET /api/artifacts/ID/versions/N/files/PATH or /text/PATH | Attachment or readable text |
| GET /api/now and /api/waiting | Sequence number, or now, you, recent, news, asks and outdated |
| POST /api/seen | Mark everything seen |
| POST /api/artifacts/ID/asks | Send version and text or update=true. Returns id. |
| GET /api/asks | Query state or item. Returns asks. |
| POST /api/asks/ASK/again | Reopen a taken request |
| POST /api/artifacts/ID/back | Send version. Returns the new version. |
| POST /api/artifacts/ID/expiry | Send keep=true or expires such as 7d |
| PATCH or DELETE /api/artifacts/ID | Send title to rename or DELETE to trash |
| POST /api/artifacts/ID/restore or /delete | Restore from trash or send revision to permanently delete |

A page in the viewer can post `lynkAsk` with up to 4,000 characters to fill in a change request. The viewer accepts it only right after a click on the page, while no dialog is open, and not in the first 5 seconds after the page opened. It never sends the request itself: the person reads it and presses Send.

Mount Content only on port 8444. Only signed, expiring `/c/` addresses and the viewer's own assets work there. Never proxy that route on the page origin. The store signs a specific version, permits only its own files and selected script and font hosts, and uses a sandbox without same-origin privileges. See [documents](documents.md).

## Backup

`lynk admin backup` starts a checked copy. `--to MACHINE` selects an eligible second machine. Otherwise placement chooses one in the backup group and records it in network.yaml. `--status` shows the last copy, restore drill and problem. The backup machine reports these under `backup` in its machine report.

Every 15 minutes the backup machine pulls an SQLite snapshot, objects, and Git bundles for settings and the encrypted vault. Settings include site and cron definitions. Copies live under `~/.local/share/lynk/backups`. Unchanged objects share disk space through hard links. The receiver checks hashes, schema, the event chain, version manifests and Git objects. Weekly it also restores into a throwaway folder.

All copies from the last day stay, then the last per day and the copy before a purge for 30 days. The newest always stays. A changed history or many permanent deletions stop rotation. Inspect the held generation and the hub before running `lynk admin backup --accept`. Later changes are checked against the held generation.

## Losing the hub

On a surviving joined machine run `lynk admin recover`. It finds the newest copy that any machine has. `--from MACHINE` takes that machine's copy instead. Its identity supplies the network and vault keys. If the old hub answers, recovery stops. Use `--force` only after choosing which copy to keep. Work since the last good copy can be lost. The next update skips version numbers so a lost link cannot open the replacement.

The new hub raises the term and announces it repeatedly. Peers follow it when they reconnect. A former hub stops writes, restarts and puts its old folders in `old-hub-DATE` for 30 days. Two hubs with the same term stop writes until a higher term resolves the conflict. Run `lynk machine doctor` for details. Recovery keeps newer encrypted project files on the target. A member with a newer version also sends it to the hub.

For a planned move run `lynk admin hub MACHINE`. The old daemon drains writes, then the target checks a copy and prepares the next term. Meanwhile the old hub makes a checked copy of its own, so `lynk admin recover` works even if the new hub is lost at once. The old daemon records its decision before asking the target to start. If interrupted before that decision the old daemon reopens writes. Afterwards it keeps trying the same transfer until the new hub takes over. While a committed target is unreachable the old hub stays read-only. After five minutes the page, `lynk admin status` and `lynk machine doctor` show a warning.

If the target has been lost, run `lynk admin recover --force` on the waiting old hub. This keeps its data from before the move. **Changes made on the target may be lost.** The old hub advances two terms so that the target steps down if it reconnects. For an interrupted move with no commit, the target discards its staged copy once it confirms the cancellation with the hub.

Backups retry with increasing delays up to an hour. The hub reports a problem after a day without a checked copy. A copy must include the previous settings and vault history. A damaged local object is fetched again from the hub. Every machine expires its own copies, even after another machine takes over backups.
