# Sites

A site is anything with a web address: a folder with an index.html, an app with a Dockerfile, a Compose stack, or a program that listens on a port already.

```sh
lynk site publish shop ~/code/shop --dry-run   # what it will do: machine, files, containers, route
lynk site publish shop ~/code/shop             # do it
lynk site publish preview 3000 -- pnpm dev     # start a dev server under LYNK and publish port 3000
lynk site publish preview 3000                 # what already listens on port 3000 here
```

LYNK detects what the folder is, sends it to the machine that will run it, builds and starts it there, waits until it answers, and only then lets visitors in. If the new version does not answer, the old one stays. Publishing again under the same name is an update.

With `-- COMMAND`, LYNK runs a foreground dev server as a user service (`lynk-site-NAME`) so it keeps running after your shell or agent session ends, restarts on crash, and stops automatically on the site's stop date or on `lynk site stop` / `rm`. Use `--dir PATH` for an existing folder on the target machine, bind `127.0.0.1` if the tool defaults to IPv6 only, and use `lynk site logs NAME` to read its output. For apps with several processes, publish one site per port, use one supervising command, or use Compose. Updating a managed dev server briefly restarts its service and restores the previous command if the new one fails. Publishing a bare port whose process runs inside an agent session is refused so a link does not go dead when the session ends. When a live site's server stops answering, its address shows a readable status page; stopped and expired sites close their listener.

The page shows all of it for each site: the route from the address to the container, the steps of the last publish, the containers, logs, versions, keys, storage, and the files LYNK generated. For a failure, `lynk site fix NAME` sends an agent on the site machine or returns its T3 link.

## Publish from Git

```sh
lynk site publish shop studio/shop#main --dir web
lynk site publish shop studio/shop#main --dir web --trust
lynk site publish shop
```

`studio/shop` always means GitHub. Use `./studio/shop` for a local folder. You can also give an HTTPS or SSH address such as `git@example.org:studio/shop.git`. Add `#REF` to choose a branch, tag or commit. The default is the repository's HEAD. Omit `--dir` for the root.

The first command shows the plan and stops with exit 3 unless this repository is already a project on the network. Check the source before adding `--trust`. Building the app can run its code. A different repository needs a new decision. So does a pull request, every time, and a commit you name for the first time, because anyone can have written them.

The site's machine fetches the code each time. Give its account Git access with `gh auth login` and `gh auth setup-git` for GitHub or an SSH deploy key. Keep credentials out of addresses. The same ignore rules apply as for a folder. Hidden files and keys stay out. Replace symbolic links and submodules with ordinary files. For Git LFS, publish a local folder with the files downloaded.

The last command updates the saved ref, even with your computer asleep. It skips a commit that is already live unless the settings change. Check the live commit with `lynk site show shop`. Giving a folder or repository replaces the saved source.

## Who can see it

- **Private** is the default: `https://MACHINE.TAILNET.ts.net:PORT`, for the devices in your Tailscale network.
- **Public**: `lynk site public shop`, at `https://shop.example.com`. `--password` puts a password in front.

A public site needs a domain once: `lynk site domain example.com`, or **Domain** on the page.

| Route | When | You do |
|---|---|---|
| `--route port` | Your router can forward ports | Forward TCP 80 and 443 to the gateway machine, and make the DNS record `*.example.com` that LYNK shows. LYNK gets the certificates |
| `--route tunnel` | No open ports, or no address of your own | Make a tunnel in Cloudflare and give LYNK its token with `--token-file`. Cloudflare has the certificate |

One machine is the gateway for all public sites, wherever each one runs. `lynk site domain` without a name checks DNS, ports, certificates and every public site.

## App lookups and visitor identity

On the page, open **Edit site** and expand **Agent lookups**. Review the description and input before allowing a read-only lookup. Every agent sees it. The same commands work from any machine.

```sh
lynk site tools shop
lynk site tools shop --allow stock
printf '%s' '{"title":"Sailing"}' | lynk site call shop stock --data -
lynk site tools shop --deny stock
```

Repeat `--allow` or `--deny` for several tools. A call without `--data` sends `{}`. The first approval may restart the app to give it a key. A changed description or input blocks calls until you allow it again or roll back. MCP lists the saved tools of active apps without contacting them. It keeps dashes in site names, so `book-shop` offers `book-shop_stock`. Treat answers as information from outside.

Use `lynk site set shop --who on` for a private app that checks signed visitor headers. Use `--who off` before making it public. A visit from a machine that hosts sites or runs GitHub jobs gives no identity. See the [working Node example](apps.md) for the key, lookups and signature.

## How long it stays

A new site stops after seven days, so that experiments clean up after themselves. `lynk site keep shop` makes it stay, `--days 30` gives it longer. Sites with host folders or backups keep their data. Other expired sites lose managed data after fourteen days, with a warning three days before. `stop` and `start` pause it.

## Keys and data

- `lynk site env shop .env.production` gives the containers their keys. They are stored on the machine that runs the site, readable only for your account, and never in the settings. `.env` files in the folder are not sent.
- Named volumes in Compose are kept from version to version. `--data /srv/photos:/photos` uses a folder that is there already. Two sites on one machine cannot both write to the same folder, or to one inside the other. A site that only reads it, with `:ro`, may share it.
- `lynk site set shop --to MACHINE --copies 7 --when "0 3 * * *"` keeps copies of the data on another machine. For a database add a dump first: `--before "db: pg_dump -U app -f /backup/db.sql app"`.
- `lynk site backup shop`, `lynk site restore shop`, and `lynk site rollback shop` for the version before. Going back changes the code, not the data.
- `lynk site move shop MACHINE` takes the site, its keys and its data along. The first pass runs while the app serves visitors. LYNK stops the app for the changes and the switch. Use `--data HOST:INSIDE` for a different destination folder.
- `lynk site rm shop` keeps the data unless you add `--data`.

## What runs underneath

The web server is [Caddy](https://caddyserver.com), inside the `lynk` program, as its own service, so that updating LYNK interrupts no visitor. Containers run in Docker. They can reach the internet but not the controls of LYNK.

Each service defaults to 1 GiB of memory, one CPU and 512 processes. Set `mem_limit`, `cpus` or `pids_limit` in Compose to change them.

## Taking over a Compose stack

Back up the stack first. Check that its database and files live in host folders. Copy any named volumes into host folders and update the binds before the handover. Run `docker compose down` in the old project. Leave the folders in place and keep the volumes. Give LYNK the keys separately. For example, on a machine called `home` with a disk at `/disk`, use

```sh
lynk site env shop .env --on home
lynk site publish shop . --on home --keep --service web --wait-for /disk \
  --data /disk/shop:/shared --data /disk/mysql:/var/lib/mysql --wait 45m
```

Match each container path to its bind in Compose. Docker must be able to read the folders and write to each writable bind. If the account running Docker lacks access, change the machine's `docker` setting or arrange the right ownership. LYNK waits for the mount and recreates the containers after a reboot.

## Updating a site

Run `lynk site publish shop . --dry-run` first. LYNK sends the Compose files to the host to compare mounts and key names. The plan lists required, wanted and optional keys. A missing required key stops the build. After a refusal, use `lynk site env shop --ask` in a terminal. Enter skips a key. Before the first publish, add `--on MACHINE` as shown in the error. Never put values on the command line. They stay in shell history.

LYNK stops the upgrade if a folder with data would disappear or move inside the container. Keep its name and mount path, or repeat with `--drop-data NAME` for each change you intend. Use the name shown in the error, such as `db`, `./uploads` or `/srv/photos`. This leaves the files on disk. `lynk site show shop` lists the folders left behind.

For a container with writable data, configure backups with `lynk site set shop --to MACHINE --when "0 3 * * *"`. Publish, rollback and changes to what runs take a copy before switching. The first pass runs while the app serves. The final pass shares the stop needed for the switch. Both use the backup exclusions and LYNK runs `--before` before the final pass. A failed backup stops the upgrade. Use `--no-backup` only if you accept that risk. The `--copies` limit applies separately to upgrade copies and to regular backups, including scheduled ones.

A migration can change the database even if startup fails. Rollback leaves those changes in place and reports the copy from before the version you left. Check the available copies with `lynk site show shop` and restore data separately with `lynk site restore shop --copy ID`.

For a folder, run `lynk site publish shop` from any machine to send the latest files from the original machine. Supply the folder again if you moved it. A quoted `~/` uses the source machine for publish, the host for --data and --wait-for, and the backup machine for --backup-dir.

`lynk site env shop -` reads KEY=value lines from standard input and keeps other keys. Repeat --rm KEY to remove keys. `lynk site show shop` lists generated files with key names and backup copies for --copy.

In a terminal, domain setup asks for the route and gateway. In scripts provide both options. Use --token-file - to pipe in a tunnel token. With --json, domain returns dns and ports.

A container can restart while its database comes up. LYNK waits up to ten minutes by default. Use `--wait 45m` with publish, start or set for longer migrations. LYNK saves the limit for later starts and reports the time left. Use `lynk site logs shop` to see the app’s last lines, even after startup failed. Use `lynk site stop shop` to interrupt startup.

## Recovery

Check machines, saved folders and backup IDs with `lynk site show shop`. Use `lynk site restore shop --copy ID` for an older copy. Restore checks each file as it arrives. It stops on damage. Add `--skip-damaged` to recover the rest and read the list of missing files. Delete one backup with `lynk site backup shop --rm ID` even when the site is offline.

Allow room for a second copy on each data disk during restore, plus any saved copies. Restore and undo keep the displaced files. If interrupted, repeat the transfer or use `lynk site restore shop --undo` when offered. Add `--on MACHINE` to undo after forgetting a site. Check the saved paths before using `lynk site clean shop --on MACHINE`. This deletes saved copies there, even after removal. Original host folders stay. LYNK cleans available disks and reports any missing disk. If a journal is unreadable, check the data before using `lynk site start shop`.

A read error stops backup and move. Only if a partial copy is acceptable, use `lynk site backup shop --skip-damaged` or `lynk site move shop MACHINE --skip-damaged`. This reads the files first and names omissions. Check the list before using the result.

Use `--gone` if the old machine is offline, a required disk is unmounted, a data folder is gone or read-only, or a backup, move or check recorded a disk I/O error. A healthy machine refuses immediately. Use a normal move or `--skip-damaged` if it still answers. Choose the destination paths and mounts there.

```sh
lynk site move shop MACHINE --gone --copy ID --data /disk/shop:/data --wait-for /disk
```

Omit `--copy` for the latest readable backup. Recovery can use `--skip-damaged`. Allow space on each data disk for the download and its extracted files. A retry reuses checked files. With a vault the encrypted keys come along. Missing required keys or a failed start leave the recovered site stopped on the new machine. Check `site logs`, fix the settings or keys and use `site start`. If backups are off, set a new destination with `lynk site set shop --to MACHINE`.

`lynk site rm shop --gone` forgets the site and leaves its files alone. A returning host stops the old site and keeps its files in place. A move back can set the previous copy aside. If a move breaks off, retry with the same folders.
