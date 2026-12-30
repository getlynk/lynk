# Running LYNK

| | |
|---|---|
| How is everything? | `lynk admin status`, and the first page |
| Update | `lynk admin update --all`. `--check` only looks, `--back` returns to the version before. A machine that is publishing or moving a site finishes that first, for at most ten minutes |
| What changed in the settings? | `lynk admin history`, then `lynk admin undo REV` |
| Second copy | `lynk admin backup --status` |
| Take over from a lost hub | `lynk admin recover` |
| Move the hub | `lynk admin hub MACHINE` |
| Remove a machine | `lynk machine rm NAME`, and `lynk admin uninstall` on it |

## What needs attention

`lynk admin status` and the first page use the same machine reports. Fixes come first, most serious first. A sleeping machine counts only if it should stay on. When a machine is away, its last report does not create more warnings. Check again after a repair. Exit 3 means there are fixes. The suggestions under **Next** are optional.

With `--json`, `fixes` lists `code`, `severity` (critical, error or warning), `what`, `about`, `command` and `ask`. A failed command can return `code` and `later: true` when waiting helps. On any command, `next` lists commands with a reason and an optional `ask`. Never run one with `ask: true` without asking the person. Fill in names such as MACHINE first. Cron dates are in `upcoming` and the runner’s next job explanation is in `next_job`.

| Common [codes](../internal/cli/codes.go) | What to do |
|---|---|
| `unknown_command`, `unknown_option`, `missing`, `bad_value` | Check the spelling, required arguments and values in the suggested help. |
| `machine_away`, `hub_away` | Check power, Tailscale and LYNK on that machine. |
| `hub_paused`, `daily_limit`, `rate_limit` | Wait for the move to finish or the limit to clear. |
| `settings_conflict` | Read the latest settings before repeating the edit. |
| `hub_conflict`, `hub_move`, `restore_interrupted` | Check the copies with the owner before recovery. |

## Upkeep

**Updates** are signed. A program that does not start properly is put back by itself. Sites stay up, and crons that run go on. All machines should have the same version. The page says so when they don't.

**Backups** of what the hub has (settings, keys, artifacts) go to a second always-on machine, once there is one, every fifteen minutes, are checked, and are restored once a week as a test. The data of your sites is separate: see [sites](sites.md). [Artifacts and recovery](store.md) has the details.

**A lost hub** loses no key, because every machine has it. `recover` on any machine starts a new hub from the last copy, and the other machines follow. When the old one comes back, it steps down and puts its data aside.

**Cleaning.** Compare free space across machines with `lynk disk list`. Run `lynk disk show [NAME] [--scan]` for one machine. Add `--scan` to measure folders again. The breakdown accounts for 100% of the disk, including free and reserved space. It flags shared blocks and space LYNK cannot inspect. As samples build up, check the fastest growing categories and the estimated days until free space reaches the floor. Use `--json` for the growth rate.

Preview with `lynk disk clean --dry-run`. Add `--on MACHINE` for another machine or `--only CATEGORY` to limit the work. The default, `--tier safe`, runs nightly (catching up after sleep on mains power) and sooner when space gets tight. On machines without a `person` owner, an emergency also runs moderate items automatically. Otherwise, `lynk disk clean --tier moderate` previews more items; review them before adding `--yes` to delete them. Both tiers leave items marked “ask” alone.

- Safe cleanup checks that T3 has finished with a worktree and Git shows its work was pushed or merged. Active, locked or changed worktrees stay, including those with files hidden by Git flags. Ignored files block removal except for known disposable folders such as `node_modules`, `.next`, `.turbo`, `.expo` and `Pods`, and `.env` files whose values are saved in the vault.
- Generated folders must contain zero tracked files. LYNK keeps folders with release files such as `.aab`, `.apk`, `.ipa`, `.xcarchive`, `.dSYM` or `mapping.txt`.
- Recent caches stay warm for seven days by default, five when space is tight and one in an emergency. The Go build cache has a separate target of 3% of disk space, 1.5% when tight and 0.5% in an emergency. Oldest eligible entries go first.
- Docker cleanup uses local `unix://` engines only. It covers build cache and unused dangling or LYNK-labelled images. It skips volumes and remote contexts. `lynk disk set NAME --all-images yes` adds other unused images to the moderate tier.
- LYNK runs `pnpm store prune` only on Linux to preserve APFS clones on macOS. In `/tmp` it looks for known caches, test leftovers and dead sessions. In Xcode’s `DerivedData` it prunes intermediate files and indexes but keeps `Build/Products` and `Logs`.

Use `lynk disk set NAME` to change the rules. Choose `--auto safe` or `--auto off`. Set the emergency floor with `--floor-gb N`, a higher warning threshold with `--warn-gb N` and the cache window with `--warm-days N`. Use `--mount PATH` to watch another local disk and `--freeze "09:00-17:00 UTC"` to pause cleanup during those hours. Protect tools or paths with `--keep go --keep code/big`. Repeat each list flag for every entry you want to keep, since it replaces that list.

LYNK checks disk space every six hours while every watched disk is fine, and every hour once any disk is at watch or worse or filling quickly. Nightly cleanup still runs at 03:00. Extra local storage pools are report-only and never cleaned or walked on spinning disks; they use capped free-space limits (watch at 150 GB, tight at 100 GB, floor at 50 GB, or percentages on smaller disks) rather than flat percentages, and warn when projected to hit their floor within 14 days (7 days for the system disk).

LYNK also ends what a forgotten worktree leaves running. Nobody used it for a day: its dev servers stop, and `lynk server start NAME` brings them back for two weeks. Nobody used it for seven days: its database copy goes. A T3 thread or subagent working there, another agent, a Git change and an open connection to its server, such as a browser, all count as use. Time the machine sleeps does not count, and what LYNK can't check counts as used. Main checkouts, services, containers, simulators, copies with a name and copies whose `--days` are not over stay. So does everything of a worktree you lock with `git worktree lock`. `--keep servers` and `--keep databases` switch this off.

Watch for early warnings about low space (`disk_tight`) or growth toward the floor (`disk_regrowth`). `disk_full` and `disk_tmp_full` report errors on a watched disk and on `/tmp` respectively. `lynk disk fix NAME` sends an agent with safety rules to inspect the machine using `lynk disk show NAME`.

**Watching.** The page and your phone tell when a disk fills up, a service stops, a certificate runs out, a cron fails or a machine that should be on is gone. 

To have LYNK watch services it did not start: `lynk machine set NAME --watch "shop=shop-*"`. A message comes when something was down for over an hour, at most one a day for each group, and it names everything. The page shows each failure with its log. From there you can run it again, send an agent (`lynk machine watch fix shop --on NAME`, with the project set by `--watch-project shop=PROJECT`) or hide it until something else fails. `--watch-protect shop=yes` keeps LYNK from ever stopping these services.

The page and `lynk admin status` show the T3 link or why no agent started. Each machine starts up to three agents automatically in ten minutes. Others wait. A manual request skips the wait. While an agent works, follow its link. Once it finishes, you can send another if it only explained the failure or a later run failed. If a repair times out at startup, check T3 before sending another agent.

**In T3 Code**, ask an agent how things stand. It calls LYNK's `look` tool, and you get a card with the same state: what needs a look and the machines, or your sites, crons, hooks, servers, work or disks. Press a row for its details, Log for the end of its log and Refresh for the state now. Refresh works while the agent's session is open. After that the card keeps what it showed, with the time.

**A project can say itself what is wrong**, where the system sees nothing: `--watch-report "shop=./scripts/wrong.sh"`. LYNK runs the command in the project every ten minutes. It prints a JSON list, empty when all is well:

```json
[{"name": "Weekly import", "what": "stopped by its own check", "detail": "two sources differ", "since": "2026-12-01T10:00:00Z"}]
```

`name` and `what` are required. The rest works as for a service that is down.

## Where things are

| Folder | Has |
|---|---|
| `~/.config/lynk` | who this machine is, and the network's keys. Keep it private |
| `~/.local/share/lynk` | settings, vault, artifacts, sites, copies |
| `~/.local/state/lynk` | logs and history of runs |
| `~/.local/bin/lynk` | the program |

Services: `lynk` and `lynk-gateway`, as systemd user units on Linux (`systemctl --user status lynk`) and LaunchAgents on macOS.
Ports: 8443 to 8445 and one per private site, on the Tailscale address. 80 and 443 only on the gateway machine for public sites. 8940 between the machines.
