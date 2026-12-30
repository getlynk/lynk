# Crons

A cron is a command that runs on a schedule, on one of your machines, whether or not you are signed in.

```sh
lynk cron add daily-report --when "30 7 * * 1-5" --readme docs/daily-report.md -- npm run report
```

Or **Create a cron** on the page, which shows the next runs while you type the schedule.

- **The readme is required.** Say what it does and why, what it reads and writes, what a failure means and how to fix it. You will need it in half a year, and the agent that looks into a failure reads it first.
- **Where.** In the project folder you are in, on the machine with the most room, unless you say `--project`, `--dir` or `--on`.
- **When.** Five fields as in crontab, or `@hourly`, `@daily`, `@weekly`, `@monthly`, `@yearly`, in the time zone of your network or in `--zone`. When clocks change, a cron at a fixed hour still runs exactly once.
- **Never twice at a time.** While a run is still going, the next one is skipped. After `--timeout`, normally an hour, it is stopped with everything it started.
- **No AI in quiet runs.** A cron is a plain command and costs no tokens. When something may need an agent, let a script look first and [start one](work.md) only when it found something. A cron can also run an agent every time. That uses tokens in every run, so keep it for tasks that need judgement.
- **Missed.** If the machine was off, the run is skipped. `--missed run` makes up for it once, when the machine is back.

## When one fails

You get one message, not one per run. After it worked again, the next failure is a new message. With `--on-fail tell` (normal) an agent reads the output and the readme and tells you what is wrong. `fix` lets it repair the cause. `nothing` only shows it on the page. `lynk admin notify` sets where messages go (T3 Code, ntfy, a webhook) and which agent looks, or switches agents off.

Use `lynk cron show NAME` to see the T3 link or why no agent started. `lynk cron fix NAME` sends an agent to the last failure or returns the existing link. If the agent has finished, you can send another after an explanation or a newer failure. Follow up in T3 Code.

## See and change

```sh
lynk cron list                         # all of them, with the last result
lynk cron show daily-report            # readme, next runs, history
lynk cron logs daily-report            # what the last run printed
lynk cron run daily-report             # now
lynk cron set daily-report --when "@daily" --readme new.md
lynk cron stop daily-report            # pause, and start
lynk cron move daily-report MACHINE
```

Every change is kept: `lynk admin history` shows them and `lynk admin undo` takes one back.
