---
name: lynk-machines
description: Choose a machine for heavy work, move work through T3 Code, check disk use, manage dev servers, services and containers, or get an iOS or Android simulator.
---

# Machines

`lynk machine watch fix NAME --on MACHINE` sends a repair agent to the last failure or returns its T3 link.

Run `lynk admin status --json` for fixes in order of severity. Exit 3 means something needs attention. `next` names the command that comes next. Never run one with `ask: true` without asking the person. This also applies to `fixes`.

To show the person how things stand, use the `look` tool: it draws a card.

Use `lynk machine list` to see which machines answer, their versions, free memory, free disk and notes. Choose a reachable machine with the tools, disk and memory the job needs. Keep small edits here. Run long builds, installs and test suites as visible T3 tasks on a suitable server. Use a Mac for Xcode.

Compare free space with `lynk disk list`. Use `lynk disk show NAME` for growth and cleanup estimates. Add `--scan` for fresh sizes. Preview with `lynk disk clean --dry-run --on NAME`. Ask before confirming moderate cleanup. Use `lynk disk set NAME` for limits and exclusions, or `lynk disk fix NAME` to send an agent to inspect disk use with safety rules.

Push the branch first. Use `lynk project sync` if the checkout is missing. Pass the branch, goal, constraints and checks to the destination. Run `lynk project ready` there after switching branches.

- Move this thread with `t3_thread_handoff`.
- For delegated work, use `delegate_task` with `target.environmentId`.
- Start another top-level thread with `t3_thread_launch` only when asked.

Use `lynk server list` and `lynk server show NAME --on MACHINE` to identify a server. A dev server started directly in an agent shell stops when the session ends: to publish a dev server that stays up after your session, use `lynk site publish NAME 3000 -- COMMAND` (and manage it with `lynk site stop`, `start`, `logs` and `rm`) instead of starting it yourself. For apps with several processes, publish one site per port, use one supervising command, or use Compose. `lynk server move NAME MACHINE` includes uncommitted files and waits for the destination to listen. Add `--copy` to leave the source running. A stopped server can be started again for two weeks. LYNK stops the dev servers of a worktree nobody used for a day. Leave protected services alone.

Need an iOS simulator? Run `lynk simulator add NAME`, named after the task, instead of booting one yourself: LYNK picks the machine with the most room or puts you in line, and the command waits. It may be a Linux machine with x86Sim: that one runs apps but builds none. Build for the simulator on a Mac (`-sdk iphonesimulator`, arm64, JS bundled in or Metro reachable), copy the `.app` there, and use `x86sim --phone NAME install PATH.app`, `launch BUNDLE_ID`, `snapshot`, `tap @e3`, `screenshot FILE.png` on that machine. An iPhone Duo starts folded and x86Sim has no fold command, but it does unfold: `echo '{"steps":[{"sim_fold":{"pose":"open"}}]}' | x86sim --phone NAME flow run /dev/stdin`, or with `closed`, `half-portrait` or `half-landscape`. Its answer can come before the hinge stops: the first line of `snapshot` says which screen is on. Add `--mac` only when you need `xcrun simctl`, Xcode or XCUITest. Add `--device "iPhone Duo"`, `--system 27` or `--on MACHINE` when it matters. On a Mac, build and install on the one it names, with the ID it prints. The address it prints lets a person use it in a browser. Ask for several, each with its own name, when the work needs them side by side. Each one takes about 3 GB that others wait for, so give it back greedily: run `lynk simulator rm NAME` right after the last check that needs it, before you report, open a pull request or wait for anything. Never hold one in case you need it again: a new one takes about a minute. You get 2 hours, at most 4 with `--hours`. Still testing near the end, or before a long check? Run the same `add` again. Only when a person should try it after your thread is finished, run `lynk simulator keep NAME --hours N`, at most 24, and tell them until when. LYNK deletes it with everything on it when its time is over, or three minutes after your thread is settled or its pull requests are merged. Add `--share` only to use one of another thread together, and leave removing it to that thread.

Need Android? Run `lynk simulator add NAME --android`. All of the above holds, except that it runs on Linux and takes 6 GB. Never start an emulator yourself. Build the `.apk` for `x86_64` with the JS inside (React Native: `./gradlew assembleRelease -PreactNativeArchitectures=x86_64`), copy it to the machine it names, and use the `adb -s …` command it prints there: `install APP.apk`, `shell am start -n PACKAGE/ACTIVITY`, `shell uiautomator dump`, `shell input tap X Y`, `exec-out screencap -p > FILE.png`. For both systems, ask for two with two names.
