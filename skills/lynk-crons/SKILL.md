---
name: lynk-crons
description: Schedule a command on a LYNK machine, inspect its runs, handle failures or send a notification.
---

# Scheduled commands

`lynk cron fix NAME` sends a repair agent to the last failure or returns its T3 link.

Run from the project folder. Push the code first and check that the target has the program and its inputs. LYNK chooses a machine unless you give `--on MACHINE`.

## Let a script decide

Prefer a cron that costs no AI tokens. A plain script gets the numbers, compares them with fixed limits and ends. It starts an agent only when it found something that needs one, once for each problem:

```sh
#!/bin/sh
set -e
n=$(./count-failed-orders) # on a line of its own, so that no answer never looks like 0
if [ "$n" -ge 20 ]; then lynk work add "failed-orders-$(date +%F)" --project shop --prompt task.md; fi
```

A cron that runs an agent every time is allowed when the task itself needs judgement, such as a weekly summary of what customers wrote. Before you create one, see whether a script can do it or can skip the runs with nothing new. Run it as seldom as is useful, and tell the person that each run uses tokens and how many runs a month that makes.

## Create it

Every cron needs a readme. Give `--readme FILE` or pipe it with `--readme -`. Explain what it does and why, what it reads and writes, what a failure means and how to fix it.

```sh
lynk cron add daily-report --when '30 7 * * mon-fri' --readme - -- ./scripts/report <<'END'
Build the morning sales report so the team can plan deliveries.
Read yesterday's orders from orders.csv and replace reports/daily.csv.
Failure leaves the report stale. Check that the orders export finished,
restore any missing input, then run the report again.
END
lynk cron show daily-report
```

Use five cron fields or `@hourly`, `@daily`, `@weekly`, `@monthly`, `@yearly`. The network time zone applies unless you set `--zone Europe/London`. When the clocks change, a cron for a fixed hour still runs exactly once.

- Load env keys in the program. Keep secrets out of the command, readme and output.
- The timeout defaults to 1h. `--missed run` catches up once after downtime. The default is `skip`.
- Failures are reported once until success. `--on-fail tell` asks an agent for an explanation, `fix` lets it repair and `nothing` stays quiet and uses no tokens.
- `lynk cron list` shows status. Use `lynk cron run NAME` when safe and `lynk cron logs NAME` for output.
- Change fields with `lynk cron set NAME --when '@daily' --command './scripts/report'`. Use `stop` to pause, `start` to resume and `rm` to remove.
- `lynk cron move NAME MACHINE` needs the old machine online and idle. A paused cron stays paused, and `lynk cron run` can still try it. When the old machine is gone for good, add `--gone`.
- Send a message with `lynk phone send "Report ready"`. Inspect delivery with `lynk phone list` and channels with `lynk admin notify`.
