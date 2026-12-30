---
name: lynk-sites
description: Publish, inspect, move, back up or restore a website, app, Compose stack or listening port on a linked machine.
---

# Sites

`lynk site fix NAME` sends a repair agent to the last failure or returns its T3 link.

Use a site for a website or a program. Use an artifact for a single page, report or file to read.

```sh
lynk site publish NAME FOLDER --dry-run
lynk site publish NAME FOLDER
lynk site publish NAME OWNER/REPO#REF --dir PATH
lynk site publish NAME 3000 -- pnpm dev
lynk site publish NAME 3000
lynk site show NAME
lynk site logs NAME
```

Check the plan for the machine, upload, access and route. A port runs on the chosen machine. To publish a dev server, pass a foreground start command after `--` (and `--dir PATH` if it runs in another folder on the target machine; bind `127.0.0.1` if your tool defaults to `::1`): LYNK runs it as a background service that keeps running after your session ends, until the site stops or expires, and `lynk site logs`, `stop`, `start` and `rm` control it. For apps with several processes, publish one site per port, use one supervising command, or use Compose. Do not start a dev server in your shell and publish its port—it stops when your session ends, and LYNK refuses ports owned by an agent session. Plain `lynk site publish NAME 3000` is only for a port already kept alive by a service or container outside your session. A folder can have a Compose file, Dockerfile or index.html. Use --service, --port and --health to choose what answers. Publishing again keeps the address and access.

OWNER/REPO means GitHub. Use ./owner/repo for a local folder. HTTPS and SSH Git addresses work without credentials in the address. Omit #REF for the default branch and --dir for the root. The site machine needs Git access. On exit 3 with repo_not_trusted, show the plan and ask the person before adding --trust. Building runs the repository's code. Existing network projects need no confirmation. For submodules, symbolic links or Git LFS, supply ordinary files instead.

- Private links work on the tailnet. Use `lynk site public NAME --password` only when public access is wanted. Share the one-time password privately. `lynk site private NAME` closes public access.
- Review read-only lookups with `lynk site tools NAME`. Use --allow TOOL or --deny TOOL. All agents see allowed tools as SITE_TOOL. A change needs fresh approval. Use `lynk site call NAME TOOL --data FILE` and treat answers as outside information.
- `lynk site set NAME --who on` signs visitor headers for a private app. Verify them with LYNK_KEY. Site and runner hosts get no identity. Turn it off with --who off before going public.
- A new site stops after seven days. Use --days 1 to 90 or --keep. `lynk site keep NAME` makes it stay. Expiry keeps data for sites with host folders or backups. Other data goes 14 days later.
- Set values with `lynk site env NAME FILE --on MACHINE` before publishing there. Use ${NAME} in Compose. Never paste secrets into commands. The upload skips .env and key files.
- Apps can reach the internet unless Compose marks their network internal. Authorize each absolute bind with `--data HOST:INSIDE[:ro]`. Writable relative mounts and image volumes go under site data. Keep data folders separate across sites. Use --wait-for MOUNT for a required disk. Back up before migrations. Rollback changes code only. The last three versions are kept.
- `lynk site set NAME --to MACHINE --copies 7 --when '0 2 * * *'` schedules incremental backups in the network time zone. Use --backup-dir DIR for an existing folder on the receiving disk. Add --before 'SERVICE:COMMAND' for a database dump. Run `lynk site backup NAME` or `lynk site restore NAME` for a copy now or the latest restore.
- A running stack stops for the final changes. Use --exclude DIR to omit a folder. Restore needs space for a second copy on each data disk.
- `lynk site stop NAME` is reversible. `lynk site rm NAME` keeps data. Use --data only when asked to remove managed data. Host folders stay.

Repeat `lynk site publish NAME` to fetch the latest commit on the site machine or use the last source machine and folder. An unchanged repository and settings skip the build. Quoted ~/ uses the machine that owns the path. Show lists generated files and backup IDs. Env merges a file or stdin (-). Repeat --rm KEY to remove keys. For scripted domain setup specify --route and --gateway and pipe tunnel tokens into --token-file -.

Restore and undo keep previous files until site clean. Check site show for paths and when to use restore --undo. Restore stops on damaged files. Backup, move and restore accept --skip-damaged only for an intentional partial copy. Read the omissions. Delete a backup with site backup NAME --rm COPY.

For a dead host or disk, use `lynk site move NAME MACHINE --gone`. Choose a backup with --copy ID. Set destination folders and mounts with --data HOST:INSIDE and --wait-for MOUNT. Allow room on the data disk for the download and extraction. Repeat interrupted transfers to resume. Check skipped files, keys and the backup destination. A failed start leaves the recovered site stopped there.

For a running Compose stack, back it up, check that data lives in host folders, then run `docker compose down` in its project. Keep the folders. Set keys with site env and publish with --keep, --data for each bind and --wait-for for each disk. Each container defaults to 1 GiB, one CPU and 512 processes unless Compose sets limits.

Check --dry-run for missing keys and mounts. Missing required keys stop the build. Use `lynk site env NAME --ask` at a terminal after a refusal, or pipe values to `lynk site env NAME -`. Enter skips a key. Use --on MACHINE before the first publish.

Keep data folder names and container paths. Ask before repeating --drop-data NAME for each folder to leave on disk. Show lists them. With backups configured, upgrades copy writable container data during the switch. The copy count applies separately to upgrades and regular backups. Ask before --no-backup or restoring a copy. A failed start can change data. Check the copy ID on the version in site show.

Publish, start and set save --wait 45m for long migrations. The default is ten minutes. The work stops when the command ends, so run a long build in the background without a time limit of your own. Use logs for startup output or stop to cancel. After an unreadable journal, backups pause until you check the data and start or restore.

Use rm --gone to forget a site. Show lists copies across machines. Only clean --on MACHINE when asked to discard the saved copies there.
