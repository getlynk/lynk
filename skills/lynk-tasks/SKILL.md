---
name: lynk-tasks
description: Build an app, hook or cron that asks T3 Code for a checked answer through LYNK.
---

# Ask a task

Use `lynk task add draft --site shop --prompt FILE`. Write the owner's instructions once. Text tasks have no tools for reading files or making changes. The answer is `{"text":"..."}` unless you give a JSON Schema with `--shape FILE`.

- Publish the container again. An app on a port reads `~/.local/share/lynk/sites/shop/app.env`. Keep `LYNK_KEY` on the server. Never show it or log inputs and answers.
- From the server, POST `{task, key, data, say}` to `LYNK_URL/ask` with the site key as a bearer. Keep outside text in `data`. Check the signed-in person's access yourself.
- GET `/ask/KEY?wait=45` until the status leaves `waiting` or `running`. Show the thread link and let a person read `answer` before sending anything. Retry with the same key. For a revision or a question give a new key and `after` the last key. For `unconfirmed` check T3 first.
- From a script use `lynk task run draft --data - --key KEY --wait --json`. Capture stdout privately.
- Use `--kind agent --project NAME` only for a trusted private app. The agent can change files and takes `say` as an instruction. Never put outside text there.
