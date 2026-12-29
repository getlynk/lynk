---
name: lynk-artifacts
description: Publish a file or folder for someone to read, find an artifact, update an /a/ link, or answer a request about it.
---

# Artifacts

Use the publish tool or run `lynk artifact publish report.html --from data.csv --recipe "Run make report with the latest export"`. Give the person the link. For a running app use `lynk site publish`.

- Publish the original document or folder. Use relative paths for local assets. Keep secrets and private data out of every version.
- Find earlier work with `lynk artifact list WORDS`. Read it with `lynk artifact read LINK` or download it with `lynk artifact get LINK`.
- Update with `lynk artifact publish PATH --to LINK/v/N --note "What changed"`. Use the version you read. If it moved, check `lynk artifact diff LINK --since N` first.
- Repeat each `--from SOURCE` on updates. Include `--answers ASK` for a request, or close it with `lynk artifact answer ASK "Reason"`.
- An HTML page can collect feedback. On a click call `parent.postMessage({lynkAsk: TEXT}, "*")`. LYNK shows the text as a change request, answers with `{lynkAsk: "open"}` and, once the person sends it, `{lynkAsk: "sent"}`. No answer means the page is open somewhere else, so offer to copy the text.
- New links expire 7 days after the latest version by default. Use `--days N` for another interval or `--keep` only when asked.
- Expired and removed artifacts stay in the trash for up to 30 days. If space runs low, LYNK deletes the oldest first.
