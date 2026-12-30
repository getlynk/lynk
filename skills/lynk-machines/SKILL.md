---
name: lynk-machines
description: Choose a machine for heavy work, move work through T3 Code, and manage dev servers, services, containers and simulators.
---

# Machines

`lynk machine watch fix NAME --on MACHINE` sends a repair agent to the last failure or returns its T3 link.

Run `lynk admin status --json` for fixes in order of severity. Exit 3 means something needs attention. `next` names the command that comes next. Never run one with `ask: true` without asking the person. This also applies to `fixes`.

To show the person how things stand, use the `look` tool: it draws a card.

Use `lynk machine list` to see which machines answer, their versions, free memory, free disk and notes. Choose a reachable machine with the tools, disk and memory the job needs. Keep small edits here. Run long builds, installs and test suites as visible T3 tasks on a suitable server. Use a Mac for Xcode and iOS simulators.

Push the branch first. Use `lynk project sync` if the checkout is missing. Pass the branch, goal, constraints and checks to the destination. Run `lynk project ready` there after switching branches.

- Move this thread with `t3_thread_handoff`.
- For delegated work, use `delegate_task` with `target.environmentId`.
- Start another top-level thread with `t3_thread_launch` only when asked.

Use `lynk server list` and `lynk server show NAME --on MACHINE` to identify a server. `lynk server move NAME MACHINE` includes uncommitted files and waits for the destination to listen. Add `--copy` to leave the source running. A stopped server can be started again for two weeks. LYNK stops the dev servers of a worktree nobody used for a day. Leave protected services alone.
