---
title: Why don't we have a version 5?
description: ContainerSplice went from beta.4 to beta.6. The missing release was stopped by one line of bash that failed because it found what it was looking for.
date: 2026-12-10
status: published
---

# Why don't we have a version 5?

If you follow our releases, you may have noticed that ContainerSplice went from `v0.1.0-beta.4` straight to
`v0.1.0-beta.6`. There is a beta.5 tag in the repository, but there is nothing to download for it.

We didn't withdraw it. Our release workflow refused to build it, with this message:

```text
v0.1.0-beta.5 is not on main
```

The tag was on main. It was the newest commit there. The check failed *because* it found the commit, and the cause is
a bash pattern you may well have in your own scripts.

![Timeline: beta.4 released, beta.5 tagged but stopped by the release check, beta.6 released with the fixed check.](blog-no-v5-timeline.png)

## The line

Before our release workflow builds anything, it checks that the tagged commit is part of the main branch. A tag on
some other branch must not become a release. The check was one line:

```bash
set -euo pipefail

git rev-list --first-parent origin/main | grep -qx "$commit" \
  || { echo "::error::$TAG is not on main"; exit 1; }
```

`git rev-list` prints the commits on main, newest first, one per line. `grep` looks for a line that is exactly our
commit (`-x`) and prints nothing (`-q`). If it isn't there, stop the release.

It reads correctly, and it had passed for five tags in a row. To see what's wrong, you need three facts. Each one is
reasonable on its own.

## Fact 1: grep -q leaves early

With `-q`, grep only has to answer yes or no. Once it has seen one match, the answer can't change, so it exits with
status 0 and doesn't read the rest of its input.

## Fact 2: writing to a pipe nobody reads is fatal

The two sides of a pipeline run at the same time. When grep exits, the reading end of the pipe closes. If git then
writes another line, the kernel sends it a signal, `SIGPIPE`, and by default that kills the process.

This is useful. It's why `yes | head -n 1` ends instead of running forever. The shell reports a process killed by a
signal as 128 plus the signal number, and `SIGPIPE` is number 13, so the status is **141**.

## Fact 3: pipefail listens to everyone

Normally, the status of a pipeline is the status of its last command. Here that would be grep's 0, and all is well.

With `set -o pipefail`, the status is that of the last command that *failed*, or 0 if none did. That is usually what
you want: without it, a crash on the left side of a pipe goes unnoticed. But it also counts a left side that was
killed only because the right side had finished.

## Put together

![Sequence: git writes the newest commit, grep matches it and exits with 0, git writes again to the closed pipe and is killed with status 141, and pipefail reports 141.](blog-no-v5-sigpipe.png)

1. git writes the first line: the newest commit on main, which is the one we tagged.
2. grep matches it and exits with 0. Found!
3. git writes another line, gets `SIGPIPE` and dies with 141.
4. `pipefail` makes the whole pipeline 141.
5. The shell sees a failure, runs the part after `||`, and announces that the tag is not on main.

The message was our own guess about what a failure meant. The line had no way to tell "grep didn't find it" (status 1)
from "git was killed" (status 141).

You can see both statuses in any bash shell. `PIPESTATUS` holds one status per command:

```console
$ seq 1000000 | grep -qx 1; echo "${PIPESTATUS[@]}"
141 0
```

grep succeeded, and `seq` was killed for it.

## But it's only 12 lines

This part surprised us. The usual explanation of this bug involves a lot of output: a Linux pipe normally holds 64 KiB,
so a small writer drops everything into the pipe and is gone before the reader even looks. Our main branch had 12
commits. That's 492 bytes.

So we ran git under `strace`, which lists the system calls a program makes. When its output is a pipe, `git rev-list`
doesn't collect its lines and write them in one go. It flushes after every commit. This is a run that failed, shortened:

```text
write(1, "689546d812bdc8ed...", 41) = 41
write(1, "3918d783b1571883...", 41) = 41
write(1, "60206b4cecb3cb44...", 41) = 41
write(1, "787ab7c3f19000b2...", 41) = 41
write(1, "911f0858faba4605...", 41) = -1 EPIPE (Broken pipe)
--- SIGPIPE ---
+++ killed by SIGPIPE +++
```

The first line is the match. git got three more lines out while grep was reading it and exiting. The fifth was fatal.

Twelve commits mean twelve separate writes, and each write after the match is another chance to lose the race. With
the output going to a file, the same command makes a single write. Setting `GIT_FLUSH=0`, which turns the flushing
off, gave us 500 passes out of 500.

## Why does it fail only sometimes?

The same command on the same commits passes, then fails, then passes again. Nothing in the input changes. What changes is
**who finishes first**:

- If git writes its last line **before** grep has closed the pipe, nobody gets hurt. The lines wait in the pipe, git exits
  with 0, and the check passes.
- If grep closes the pipe while git **still has a line to write**, git is killed and the check fails.

So how close is this race? We recorded 1,000 runs at beta.5 with kernel tracing (`bpftrace`). git typically needed about 170
microseconds, less than a fifth of a millisecond, to write all 12 lines. grep has to wake up, read, match and exit
within that time to cause a failure. Here are two of those runs:

![Two traced runs. Passing: git writes all 12 lines in 172 microseconds and grep reads them at 230. Failing: grep reads one line at 44 microseconds and starts to exit at 61, and git's eighth write, at 151, is refused.](blog-no-v5-race.png)

In the run that passed, grep was slow. By the time it looked, all 12 lines were in the pipe and git had nothing left to
write. In the run that failed, grep was quick. It took the first line, found its match and left, and git's eighth write
hit a closed pipe. **The check fails when grep is quick and passes when grep is slow.**

Of those 1,000 runs, 420 failed. In most of the failures, grep's first read returned a single line. In most of the passes,
it returned all 12.

### Why 150 failures one time and 480 the next?

Neither program decides when it runs. The operating system does: it picks a CPU core for each one, makes it wait if the
core is taken, and wakes grep when data arrives. A delay of 50 microseconds on either side can change the winner.

So there is no single failure rate to find. These are batches of 500 runs, on one machine, on the same 12 commits of beta.5:

| Machine | Failures in each batch of 500 |
|---|---|
| Quiet | 473, 484, 475, 457, 465, 483, 476, 480, 464, 400 |
| Other jobs running | 173, 153, 177, 163, 128, 136, 157, 146, 202, 342 |
| All cores kept busy on purpose | 70, 100, 82 |

**The busier the machine, the more often the broken check passed.** That sounds backwards until you look at the race again.
On a quiet machine, grep gets a free core right away, reads the first line and leaves while git is still writing. On a
busy one, grep often has to wait for its turn, and that gives git time to finish.

To check this explanation, we changed only the timing on the quiet machine and left the commits and the check alone:

| What we changed | Failures per 500 (three batches) |
|---|---|
| grep starts 20 ms late | 0, 0, 0 |
| git starts 20 ms late | 2, 0, 0 |
| Both share one CPU core | 36, 26, 47 |
| Both limited to two cores | 475, 483, 477 |

- **grep late:** git always finishes first, so the bug disappears.
- **git late:** you might expect an early grep to win every time. But a grep that has been waiting is asleep, and it has to
  be woken when the first line arrives. By then git has nearly always finished.
- **One core:** the two programs can't run at the same moment, so git usually gets all its lines out in one turn.
- **Two cores:** they can run side by side again, and the failures are back.

git's own pace matters too. git can keep each commit in a separate file ("loose") or many together in one ("packed").
Reading loose commits takes longer, which spreads out the writes and leaves grep more time. With the same commits on the quiet
machine, five batches failed 485 to 497 times when loose and 348 to 471 times when packed.

This is also what makes such a bug hard to catch. A test on your laptop, a retry in CI and the real release are three
different races. A pass only tells you who won that time.

## Why did the earlier betas pass?

Because the project was young, and git had less to write. With 3 lines, git is done almost at once, and grep has hardly any
time to get in its way. With 100 lines, git is still writing long after grep has left. The public repository started with very little history: 3 commits on main at beta.1,
6 at beta.4. By beta.5 there were 12.

We made an empty test repository, added commits, and ran the old line 1,000 times at each length, always looking for
the newest commit:

![Bar chart of failures per 1,000 runs of the old check by number of commits on main: close to zero up to 6 commits, 136 at 10, 757 at 12, and above 900 from 20 commits.](blog-no-v5-failures.png)

| Commits on main | Old line: failures in 1,000 | Fixed line: failures in 1,000 |
|---|---|---|
| 1 | 0 | 0 |
| 2 | 1 | 0 |
| 4 | 3 | 0 |
| 6 | 3 | 0 |
| 8 | 18 | 0 |
| 10 | 136 | 0 |
| 12 | 757 | 0 |
| 15 | 749 | 0 |
| 20 | 975 | 0 |
| 30 | 995 | 0 |
| 50 | 988 | 0 |
| 100 | 929 | 0 |

These numbers are from one 4-core Linux machine (git 2.43, GNU grep 3.11, bash 5.2), with loose commits, and they move for
the reasons above. At 12 commits we have since seen anything from about 35% to 95% on that same machine. Don't read the
exact heights; read the shape. The line worked while the history was short, then stopped working as we kept committing.
Nobody had touched it. The [scripts](https://github.com/D41a14n/ContainerSplice/tree/main/site/blog/why-no-version-5) are
in the repository if you want to try your own machine.

Running the release again was one more race. We tried it once, and grep won again.

## The fix

```bash
git rev-list --first-parent origin/main | grep -x "$commit" >/dev/null \
  || { echo "::error::$TAG is not on main"; exit 1; }
```

The `-q` is gone. grep now takes in everything git writes, so git finishes normally, and `>/dev/null` hides the
matching line. A commit that really isn't on main still gives status 1 and still stops the release.

There's a subtlety here. GNU grep notices when its output is `/dev/null` and stops *searching* at the first match, just
as with `-q`. We worried that this would bring the bug back, so we traced that too. After the match, grep 3.11 drains the
rest of the pipe before it exits, and the writer survives. If you'd rather not depend on that, leave out the pipe:

```bash
git rev-list --first-parent origin/main > commits.txt
grep -qx "$commit" commits.txt || { echo "not on main"; exit 1; }
```

With no pipe there is no `SIGPIPE`. And if git itself fails, `set -e` stops the script right there, with git's own
error message instead of our wrong guess.

We also added a test that runs the line exactly as it appears in the workflow, with a fake `git` that keeps
writing after the match. The old line fails it every time, not just on an unlucky day.

## Check your own scripts

The pattern to look for is `pipefail` together with a reader that can leave early:

- `... | grep -q pattern`
- `... | grep -m 1 pattern`
- `... | head -n 1`
- `... | awk '/pattern/ { print; exit }'`
- `... | sed 5q`

This finds the most common one:

```bash
grep -rnE '\|[[:space:]]*grep -[a-zA-Z]*q' --include='*.sh' --include='*.yml' .
```

Not every hit is a bug. If the left side writes once and exits, it is usually done before the reader leaves. The risk
grows with the amount of output and the number of writes.

Look hardest at the negated form:

```bash
if ! list_files | grep -q 'secret.key'; then
  echo "no secret found, publishing"
fi
```

Here the same race does the opposite: the key is found, `list_files` is killed, the pipeline "fails", and the script
publishes. Our check failed in the harmless direction, by refusing a good release. This one would accept a bad one.

## Why not just release beta.5 again?

A re-run on GitHub uses the workflow file from the tagged commit, and the beta.5 tag contains the broken line. To
release under that name, we would have had to move the tag to a newer commit.

We don't want to move public tags. Someone may already have fetched it, and then the same version name would mean
two different things. A version number costs nothing, so we fixed the line and tagged beta.6. Its release started 67
minutes after the first beta.5 attempt.

Nothing was built or published for beta.5, so there is nothing to uninstall or avoid. If you're on beta.4, your next version is
beta.6. The [failed run](https://github.com/D41a14n/ContainerSplice/actions/runs/48484051640) is still there if you want
to look, and the [install page](install.html) has the current release.

So that's why we don't have a version 5: we looked for it, we found it, and that was the problem.
