# PostHog

Ask your PostHog project from any machine, in a script or by hand.

```sh
lynk posthog add shop --id 12345 --region eu --key-file -      # then paste the key
lynk posthog query shop checkout-failures --var days=7
```

The key is a personal API key with the rights **Endpoint: read** and **Query: read**, for this project only. It is kept in the encrypted vault, on all your machines, and never shown again. `--host URL` is for a PostHog of your own.

- **Endpoints** are SQL queries that you write, name and version in PostHog. Scripts need only the name: `lynk posthog query shop NAME --var NAME=VALUE`. `7` goes as a number and `true` as yes or no, because PostHog compares by type. `1.10` stays text: as a number it would lose its zero. Put a text that looks like one in quotes: `--var 'code="7"'`. Endpoints made from an insight give no table and don't work here.
- **SQL**, for anything else: `lynk posthog query shop --sql failures.sql`, or `-` for standard input.
- `--fresh` asks for new numbers instead of ones from PostHog's cache. If you had PostHog store the result of an endpoint ("materialized"), it still answers from there. LYNK then says from when the numbers are, in `--json` as `stored_at`.

The answer is a table with tabs and a header line, or `--json` with `columns` and `rows`.

| Exit | |
|---|---|
| 0 | An answer, also when it has no rows |
| 1 | No answer: not reachable, refused, no key. So a check that can't see is never mistaken for "all is well" |
| 3 | There are more rows than came back. Add a `LIMIT` or ask for less |

LYNK has no opinion about the numbers. A script decides, on a schedule as a [cron](crons.md) or when PostHog calls a [hook](hooks.md), and can [start an agent](work.md):

```sh
#!/bin/sh
set -e
answer=$(lynk posthog query shop failed-checkouts --fresh --json)
n=$(printf %s "$answer" | jq -e '.rows[0][0]')
if [ "$n" -ge 20 ]; then lynk work add "checkouts-$(date +%F)" --project shop --prompt checkouts.md; fi
```

Keep the question on a line of its own, as here. In a pipe the shell looks only at the last program, and an answer that never came would look like zero.
