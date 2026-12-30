# Projects, keys and databases

## Projects

```sh
lynk project add you/shop      # clones it on every machine and adds it to T3 Code
lynk project ready             # in a checkout or worktree: keys, packages, database
lynk project list              # where it is, and what is not pushed yet
```

`ready` finds out what a checkout needs from its lock files. It is safe to repeat, and T3 Code runs it for each new worktree. Machines pull a project by themselves when its checkout has no local changes.

What is special about a project goes into its settings, with `lynk project set` or on the page:

```yaml
repo: you/shop
dir: code/shop                 # under the home folder
setup: [pnpm install]          # instead of what LYNK detects
env: [.env, apps/web/.env]     # the files with shared keys
pull: false                    # you pull it yourself
live: true                     # services run from this checkout: agents work in a worktree
not_on: [laptop]
services:                      # what `ready` checks and the page shows
  - { name: Shop API, port: 3000, start: pnpm dev }
database:
  key: DATABASE_URL            # the .env key that gets the local address
  source: PRODUCTION_URL       # the .env key with the address to copy from, only read
  without: [audit_log]         # tables whose rows stay behind
  migrate: pnpm db:migrate
```

`lynk admin settings` lists all settings files, and `lynk admin settings projects/shop.yaml` prints one.

## Keys

Keys in `.env` files are the same on every machine, once you share them. They travel through a vault on the hub, encrypted with a key that only your machines have.

```sh
lynk env list                  # names, never values
lynk env share STRIPE_KEY      # share the value that is in this checkout
lynk env set STRIPE_KEY        # type a new one
lynk env local PORT            # different on each machine
```

A value you changed by hand is never overwritten: `lynk env list` shows it, and you choose with `share --replace` or `take`. A file that a running program has open is left alone until it stops, or until `lynk env pull`.

## Databases

With `database:` in its settings, every worktree gets its own Postgres copy, made in seconds from a clean template. `lynk db reset` starts over, `lynk db refresh` makes a new template. Production is only read. Put a file `projects/NAME.sql` in the settings to blank what should not be in a copy, such as email addresses.

A copy goes when its worktree is deleted, or when nobody used the worktree for seven days. In the second case `.env` keeps the address of the missing copy, so nothing there can reach another database by surprise. `lynk project ready` makes a new copy from the template and runs the migrations. What was changed by hand in the old copy is gone.
