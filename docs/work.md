# Work for agents

`lynk work` gives a task to an agent, once, from a script.

```sh
lynk work add nightly-2026-03-01 --project shop --prompt - <<'END'
The nightly test failed. Find out why, and fix it in this worktree. Leave one commit. Don't push.
END
```

It starts a thread in T3 Code, in a worktree of its own. **The key is what makes it once:** a second `add` with the same key, from any machine, starts nothing and shows the work that is there. So a [hook](hooks.md) and a [cron](crons.md) can find the same problem and still start one agent. Take a key that names the problem, not the run.

| Option | |
|---|---|
| `--base REF` | The commit, branch or tag to start from. Normally `HEAD` of the project there. `origin/main` is fetched first, so it is the newest |
| `--from KEY` | Start from the commit another work left, on the same machine |
| `--model PROVIDER/MODEL` | Normally the project's own choice |
| `--on MACHINE` | Normally the one with the most room that has the project and T3 Code |
| `--isolated` | A repository of its own with only that commit: no remotes, no `.env`, no database. With `--from` also what the other work changed: `git diff before`. Its thread is in the project `Automations` in T3 Code |
| `--then HOOK` | When it ends, that hook gets `{key, project, status, commit, machine, thread, link}` |

```sh
lynk work list
lynk work show nightly-2026-03-01        # state, thread, folder, and the commit it left
lynk work retry nightly-2026-03-01       # start again
lynk work rm nightly-2026-03-01          # forget it. The same key can start again
```

`rm` of isolated work also deletes its repository, with the commit, and its threads in T3 Code. Take over first what you want to keep. Other work leaves its worktree and thread.

## Limits

- **20 a day** in the whole network, counted over the last 24 hours. Beyond that nothing starts and `add` ends with 3. Change it as `work_a_day` under `agents` in `lynk admin settings network.yaml`. `off: true` there stops all of it.
- **Unconfirmed** means that T3 Code did not answer and LYNK can't tell whether the agent started. It never tries again by itself. Look in T3 Code, then `retry`. If the task never reached the machine, `retry` says so: use `rm` and add it again.
- Finished work is forgotten after 90 days.

## When the task comes from outside

The text of a crash report or an issue can hold instructions for your agent, and anyone can send a crash to a public app key. So:

- Give the agent numbers and links, and let it look for itself. Leave the text out.
- Use `--isolated`. The agent has no keys of the project and no remote to push to. It still runs under your account and can reach what your account can. For more than that, give it a machine or an account of its own.
- Keep keys out of Git. LYNK refuses to isolate a commit with an `.env` or `.env.local` in any folder, but keys in other files the agent does see.
- Let nothing go out without a person.

## A second pair of eyes

A review is one more work, started by a script that the first agent has no hand in. First the hook that hears of the end. It needs no `--public`, because only LYNK calls it:

```sh
lynk hook add review-fix --readme review-fix.md -- ./review-fix
```

Its command, `review-fix`:

```sh
#!/bin/sh
set -e
key=$(jq -r 'select(.status == "completed" and .commit != "") | .key')
[ -z "$key" ] || lynk work add "review-$key" --project shop --from "$key" --isolated --model PROVIDER/MODEL --prompt review.md
```

Then the work itself:

```sh
lynk work add "fix-$id" --project shop --isolated --then review-fix --prompt fix.md
```
