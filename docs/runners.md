# GitHub Actions on your own machines

Let your machines do the jobs of your GitHub workflows. They are usually faster than GitHub's, keep their caches, and need no minutes.

```sh
lynk runner add app --repo OWNER/NAME
```

Then write the label in a workflow:

```yaml
jobs:
  test:
    runs-on: lynk
```

Or **Add a runner** on the page. A runner can also take the jobs of a whole organisation: `--repo ORGANISATION`.

When a job waits, LYNK picks the machine with the most room and starts a runner for this one job. If none has room, the job waits, and `lynk runner show app` says why. Nothing runs while there are no jobs, and no port is opened: the hub asks GitHub.

**You need** the GitHub program signed in on the hub (`gh auth login`) as an admin of the repository. For an organisation also `gh auth refresh -s admin:org`.

## What a job gets

- **Linux**, the normal case: a new container with Ubuntu 24.04, Docker of its own, Node, Git, `gh`, Python and build tools, close to GitHub's `ubuntu-latest`. The container goes afterwards. What stays for the next job of the same runner are Docker's images and what `setup-node` and the like fetched.
- **Your own tools.** `--dockerfile FILE` with a file that starts with `FROM lynk-runner`. LYNK builds it where it is needed and renews it every week.
- **A Mac**, with `--system mac` and the label `lynk-mac`: Xcode and simulators work in no container, so the job runs as you, in a folder that goes afterwards. Only for private repositories.

| Option | Normally | |
| --- | --- | --- |
| `--label` | `lynk` | What workflows ask for. One runner per repository and label |
| `--most` | 2 | Jobs at once, on all machines together |
| `--cores`, `--memory` | 4, 8 GB | The limit for one job |
| `--on MACHINE` | any with room | Repeat it for several |
| `--arch` | amd64 if you have both kinds | Or `arm64`, `any` |
| `--docker off` | on | Jobs that need no Docker get a more closed container |

Machines that are always on take jobs by themselves. For others: `lynk machine set NAME --group runners=allow`. A laptop on battery takes none.

## Who can run code here

Whoever can push to the repository can run programs in these containers. With Docker of its own a container has wide rights on its machine (Docker calls it privileged), so treat it as if they had an account there. `--docker off` gives an ordinary container. Jobs get none of your keys and can't open the LYNK page.

**Public repositories** are refused unless you add `--public yes`: anyone can propose a change there, with a workflow that runs their code. First set Settings, Actions, General, "Require approval for all external contributors" on GitHub. These jobs get no Docker, and nothing is kept between them. For an organisation LYNK looks at whether its default runner group lets public repositories in, and refuses in the same way. It looks again every half hour.

## See and change

```sh
lynk runner list
lynk runner show app         # jobs, what runs now, where the next one would go
lynk runner logs app         # what the runner printed. The steps are on GitHub
lynk runner set app --most 4 --memory 16
lynk runner stop app         # new jobs wait at GitHub, up to a day. start goes on
lynk runner rm app
```

If GitHub can't be reached or refuses for a quarter of an hour, you get one message. Use `lynk runner fix NAME` to send an agent on the hub or get its T3 link.
