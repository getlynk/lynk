---
name: lynk-runners
description: Run GitHub Actions jobs of a repository on the user's own machines, change a workflow to use them, or find out why a job waits.
---

# GitHub Actions on LYNK machines

`lynk runner fix NAME` sends a repair agent to the last failure or returns its T3 link.

A runner says which jobs come here: those of one repository, or of all repositories of an organisation, that ask for its label. A machine with room starts a fresh runner for each job. Nothing runs in between.

```sh
lynk runner list                                  # is there one for this repository?
lynk runner add app --repo OWNER/NAME             # without --repo: the project you are in
```

Then in the workflow, `runs-on: lynk` (the label that `add` printed). Commit and push that change only if the user wants the workflow changed.

- **Linux** (normal): Ubuntu 24.04 in a container, with Docker, Node, Git, gh, Python and build tools. Use `actions/setup-node`, `setup-go` and so on for exact versions. `services:` and `docker build` work.
- **More tools**: `--dockerfile FILE`, starting with `FROM lynk-runner`. Better than installing them in every job.
- **Mac**: `--system mac`, label `lynk-mac`. The job runs as the user, right on the Mac, for Xcode and simulators. Private repositories only.
- **Size**: `--most` jobs at once, `--cores` and `--memory` for each. Type checks and browsers often need 8 GB or more.
- **Where**: any machine that allows the group `runners` and has room. `--on MACHINE` limits it. `lynk machine set NAME --group runners=allow` opens a machine that is not always on.
- **Public repositories** need `--public yes`, because strangers can propose code that runs here. Ask the user first, never decide it yourself.

## A job waits or fails

1. `lynk runner show NAME` says what waits, why, and why a machine could not start one.
2. "Waiting for a runner" on GitHub and nothing here: the label in `runs-on` differs, or the repository is not the one of the runner.
3. The steps of a job are on GitHub: `gh run view ID --log-failed`. `lynk runner logs NAME` has what the runner itself printed.
4. A job that ends without a reason often ran out of memory: raise `--memory` or give it less to do at once.

Keys for jobs belong in GitHub's secrets, not in the Dockerfile or the workflow. Change a runner with `lynk runner set`, pause it with `stop`, resume with `start`, remove it with `rm`.
