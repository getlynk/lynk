# Anonymous counts

Run `lynk admin telemetry show` to see what this computer will send.
Run `lynk admin telemetry off` to stop counts across the network.
Use `lynk admin telemetry on` to start again.

You can also set `telemetry: false` in network.yaml. LYNK sends nothing when
`CI` or `DO_NOT_TRACK` is set, in development builds or in builds without a project key.

Each computer sends one event, `lynk_daily`, to PostHog at most once a day.
It includes a random ID shared by the network, the LYNK version, the operating
system, the number of computers and these counts since the last upload.

| Count | What happened |
| --- | --- |
| `start` | The daemon started |
| `setup` | A network was created |
| `join` | A computer joined |
| `update` | LYNK was updated |
| `clean` | Cleanup ran |
| `project`, `site`, `cron`, `runner` | A project, site, cron or runner was added |
| `artifact` | An artifact was published |

Zero counts are left out. The event has no names, paths, addresses, commands
or content. LYNK creates no person profiles. PostHog sees the connection address
when it receives the request. The project is set to discard it and not to look up
a place for it.
