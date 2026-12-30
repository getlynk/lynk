---
name: lynk-projects
description: Prepare a checkout or worktree, sync projects, resolve missing or changed keys, and manage local database copies.
---

# Projects

Run `lynk project ready` from the checkout before installing, testing or starting a server, and after switching branches. Repeat safely. Use `--fresh` to repeat setup. T3 runs it for new worktrees. Exit 3 means setup finished with something to check. Missing services stay stopped until you start them.

For a pushed repository, run `lynk project add OWNER/REPO`, then `lynk project sync`. Sync registers new checkouts in T3 and keeps existing preferences. Use `pull: false` for manual updates. Use `live: true` when services run directly from the main checkout. Work in a worktree there. Only pushed work travels. Check `lynk project list` for local changes. Use `lynk project show` for the project's setup, database and simulator apps. Change settings with `lynk project set NAME --file FILE` using the full project YAML.

Limit automatic clones with `only: [machine]` or exclude machines with `not_on`. To restore a project removed in T3, add it there again.

## Keys

Start with `lynk env list`. Never put values in commands, messages or logs. Editing a file shares nothing. Use `--file PATH` to choose the env file.

- `lynk env share KEY` shares the local value. A private file can be named by path. `lynk env set KEY` reads a value from stdin.
- `lynk env take KEY` accepts the shared copy over a local edit. After checking a conflict, `lynk env share KEY --replace` chooses the local one.
- `lynk env local KEY` lets each machine keep its own. `lynk env keep KEY` records where it stays. `lynk env rm KEY` stops sharing and leaves existing files in place.
- `lynk env pull` applies waiting changes even while a program runs. Restart affected programs and clear stale shell overrides.
- After recovery, `lynk env list` shows conflicting copies by machine. Use `lynk env resolve KEY --copy 0` for the hub or choose a listed number.

For a configured simulator app, run `lynk server start APP` in its checkout on the build machine. Its build command receives `APP_ID`, `APP_SCHEME` and `CHECKOUT`.

## Databases

Check the machine and copy with `lynk db list`. Copies can contain personal data. Never publish it. Production is only a dump source. `lynk db refresh --from MACHINE` updates the template. Existing copies keep their data.

Ready creates copies in worktrees. Main checkouts keep their own address. Migration and companion commands stop if any database key, including the dump source, may reach a different database. Check that key before adding a read-only exception to `database.allow_remote`.

A worktree nobody used for seven days loses its copy. If its `lynk_tree_…` database does not exist, run `lynk project ready`. Never point `.env` elsewhere.

Use `lynk db start` for the checkout's companion service. `lynk db reset` replaces this checkout's copy. `lynk db add NAME` makes a separate seven-day copy. Choose another lifetime with `--days N`.
