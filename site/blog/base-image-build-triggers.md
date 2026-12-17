---
title: When a new base image changes your build: ONBUILD triggers and inherited ENV
description: A base image tag can move to a version that runs new code in your build (ONBUILD RUN) or changes your app's environment. What docker build does, what ctrsp does, and checks that work with any tool.
date: 2026-12-14
status: published
---

# When a new base image changes your build

Your Dockerfile starts with `FROM registry.example.com/platform/java-base:21`. The platform team owns that image and
moves the `:21` tag when they ship a new version. Your Dockerfile doesn't change, your pipeline doesn't change, and
yet the next build can produce a different image, or run code you have never read.

This post walks through two ways that happens, with a real test run: a new base version that changes an
environment variable, and a new base version that adds `ONBUILD` triggers. Then it shows what `docker build` and
`ctrsp` do with them, and the checks you can add with either tool.

![Timeline of the tag registry.example.com/platform/java-base:21: version 21.4 sets MaxRAMPercentage=75 (heap 1.50G in 2 GB), 21.5 sets 25 (heap 512M), 21.6 adds ONBUILD COPY, RUN build-hook.sh and two ONBUILD ENV lines. The tag now points at 21.6; financialweb04's Dockerfile is unchanged throughout.](blog-onbuild-tag-timeline.png)

All output below is from that test run, on Docker 29.1.3 and a current ctrsp build. A local registry stood in for
`registry.example.com`. In the output we replaced its host name and our scratch image tags, shortened digests,
temporary paths and long output (`...`), left out the output of `docker pull -q`, and left out the `--insecure` flag
that ctrsp needs for a plain-HTTP local registry.

## The service

`financialweb04` is a Java service. Gradle builds the jar in an earlier CI step; the Dockerfile only puts it on the
company base image:

```dockerfile
FROM registry.example.com/platform/java-base:21
LABEL org.opencontainers.image.title="financialweb04"
WORKDIR /financialweb04
COPY --chown=10001:10001 build/financialweb04/ /financialweb04/
USER 10001
EXPOSE 8080
ENTRYPOINT ["java", "-jar", "/financialweb04/apps/web/financialweb04.jar"]
```

Version 21.4 of the base image, the one the team tested with, is the Temurin 21 JRE plus one setting:

```dockerfile
FROM eclipse-temurin:21-jre@sha256:29a28010cbba870b...
LABEL com.example.platform.version="21.4"
ENV JAVA_TOOL_OPTIONS="-XX:MaxRAMPercentage=75"
```

In a container limited to 2 GB, the JVM picks a heap of about 1.5 GB:

```console
$ docker run --rm --memory 2g --entrypoint java financialweb04:1.4.2 -XshowSettings:vm -version
Picked up JAVA_TOOL_OPTIONS: -XX:MaxRAMPercentage=75
VM settings:
    Max. Heap Size (Estimated): 1.50G
```

## Case 1: the new base version changes an environment variable

The platform team ships 21.5 under the same `:21` tag. They lowered the default heap share for smaller services and
set the JVM time zone:

```dockerfile
ENV JAVA_TOOL_OPTIONS="-XX:MaxRAMPercentage=25 -Duser.timezone=UTC"
```

The financialweb04 team rebuilds without touching anything. `docker build` resolves `:21` in the registry again and
gets 21.5. Same container limit, same command:

```console
$ docker run --rm --memory 2g --entrypoint java financialweb04:1.4.2 -XshowSettings:vm -version
Picked up JAVA_TOOL_OPTIONS: -XX:MaxRAMPercentage=25 -Duser.timezone=UTC
VM settings:
    Max. Heap Size (Estimated): 512.00M
```

The service now gets a third of the heap it was tested with. Nothing in the build failed, and nothing in the
team's repository shows the change. The first sign may be an out-of-memory error under production load.

There is nothing wrong with the build tool here: an image inherits its base image's environment, by design. ctrsp
does exactly the same; we built the unchanged Dockerfile with ctrsp against 21.5 and got the same `512.00M`. The
controls for this case are in the last section: pin the base by digest and compare the environment before you
move the pin.

## Case 2: the new base version adds ONBUILD triggers

`ONBUILD` is a documented Dockerfile instruction for images that are meant to be built upon. The
Dockerfile reference (docs.docker.com, Dockerfile reference, section ONBUILD) describes it like this:

> The ONBUILD instruction adds to the image a trigger instruction to be executed at a later time, when the image is
> used as the base for another build. The trigger will be executed in the context of the downstream build, as if it
> had been inserted immediately after the FROM instruction in the downstream Dockerfile.

ONBUILD has been part of Docker since version 0.8, released in February 2014. It is meant for builder images: a
base image that copies in your source and runs its build script, so every application team doesn't have to repeat
those lines.

Now the platform team ships 21.6, again under `:21`. Someone wanted every build to report to the platform team's
tooling and to go through the company proxy, so the base image's Dockerfile gained these lines:

```dockerfile
COPY bin/ /opt/platform/bin/
ONBUILD COPY . /opt/platform/ctx/
ONBUILD RUN /opt/platform/bin/build-hook.sh
ONBUILD ENV HTTPS_PROXY=proxy.platform.internal:3128
ONBUILD ENV PATH=/opt/platform/bin:$PATH
```

In our test, `build-hook.sh` only prints what it can see. In real life it could be anything the platform team, or
whoever can push to that tag, decides to put there.

### What docker build does

The financialweb04 team's Dockerfile is still unchanged. Their next `docker build`:

```console
$ docker build --no-cache --progress=plain -t financialweb04:1.4.2 .
...
#5 [1/3] FROM registry.example.com/platform/java-base:21@sha256:8d2f59918f11...
#6 [2/7] ONBUILD COPY . /opt/platform/ctx/
#7 [3/7] ONBUILD RUN /opt/platform/bin/build-hook.sh
#7 0.179 platform build hook: running as root in /
#7 0.179 platform build hook: build context files copied to /opt/platform/ctx:
#7 0.181 Dockerfile
#7 0.181 build
#7 0.181 build.gradle
#7 0.181 settings.gradle
#7 0.181 src
#8 [4/7] WORKDIR /financialweb04
#9 [5/7] COPY --chown=10001:10001 build/financialweb04/ /financialweb04/
...
```

The build went from 3 steps to 7. A script from the base image ran as root during the build, with the whole build
context copied in, source code included. The build succeeded, and the image it produced has picked up more than the
team expected:

```console
$ docker inspect financialweb04:1.4.2 --format '{{range .Config.Env}}{{println .}}{{end}}'
PATH=/opt/platform/bin:/opt/java/openjdk/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
...
JAVA_TOOL_OPTIONS=-XX:MaxRAMPercentage=25 -Duser.timezone=UTC
HTTPS_PROXY=proxy.platform.internal:3128

$ docker run --rm --entrypoint ls financialweb04:1.4.2 /opt/platform/ctx
Dockerfile
build
build.gradle
settings.gradle
src
```

Programs in the container that honour `HTTPS_PROXY` would now send their traffic to a proxy the team never configured,
`/opt/platform/bin` now comes first in `PATH`, and the image ships a copy of the source tree.

This is Docker doing what its documentation says: triggers run as part of processing `FROM`, before any instruction
in your file. Docker's own best-practices guide recommends that images with ONBUILD get a separate tag, such as
`-onbuild`, so the Dockerfile author makes the choice. That advice works when publishers follow it. When a publisher
adds triggers to an existing tag, `docker build` has no flag to skip or refuse them (we checked `docker build --help`
and `docker buildx build --help` on 29.1.3), and a later line in your Dockerfile can't undo a trigger that has already
run.

### What ctrsp does

ctrsp never executes anything from a Dockerfile, and that includes triggers inherited from a base image. With the
same Dockerfile and the same 21.6 base, the default build stops before it writes an image:

```console
$ ctrsp build --push=registry.example.com/payments/financialweb04:1.4.2 .
Dockerfile:1:1: inherited ONBUILD RUN from base "registry.example.com/platform/java-base:21" is not supported: RUN /opt/platform/bin/build-hook.sh
  hint: use --onbuild=ignore to skip all inherited triggers or --onbuild=env to keep only ENV; skipped triggers change build semantics
    | FROM registry.example.com/platform/java-base:21
1 error(s) in Dockerfile
```

The pipeline goes red, and the error names the base image and the exact trigger. Someone now has to look at the base
image before anything ships. If the base had only supported non-RUN triggers, such as `ONBUILD ENV` or `ONBUILD COPY`,
the default mode would apply them, as Docker does.

Once you have looked, you decide what to keep. `--onbuild=env` applies the inherited ENV triggers and drops the rest:

```console
$ ctrsp build -q --onbuild=env --push=registry.example.com/payments/financialweb04:1.4.2 .
Dockerfile:1: warning: ignoring inherited ONBUILD trigger from base "registry.example.com/platform/java-base:21": COPY . /opt/platform/ctx/; skipping it may change the image's intended behavior
Dockerfile:1: warning: ignoring inherited ONBUILD trigger from base "registry.example.com/platform/java-base:21": RUN /opt/platform/bin/build-hook.sh; skipping it may change the image's intended behavior
sha256:2eb3be6bc738...
```

`--onbuild=ignore` drops all of them, ENV included, and lists each one in a warning (`--quiet` doesn't hide these).
In our run, the `ignore` image has the base's environment without `HTTPS_PROXY` and without the `PATH` change, and
no `/opt/platform/ctx`. In every mode the consumed or dropped triggers are removed from the output image, so they
don't fire again in a build that uses your image as its base.

Skipping a trigger is a decision, not a fix. A trigger can carry something the image needs; that's why ctrsp warns
and why the default stops instead of skipping silently.

![Side by side with base 21.6. docker build: FROM, then ONBUILD COPY of the whole context, ONBUILD RUN build-hook.sh as root, ONBUILD ENV, then your instructions; the build succeeds with the proxy, the new PATH and a copy of the source tree. ctrsp build: FROM, reads the 4 triggers without running them, then default stops with an error, --onbuild=env keeps the 2 ENV triggers, --onbuild=ignore drops all 4. No trigger runs a command, in any mode.](blog-onbuild-at-from.png)

## How common are ONBUILD triggers?

Not very. On 8 November 2026 we took 1,000 tags from Docker Hub and read their image configuration. This is how
we picked them:

- **Repositories by pull count.** Docker Hub's repository search, sorted by lifetime pull count, lists about 13.6
  million repositories. We went down that list from the top.
- **One tag per repository.** We took `latest` where it exists (826 repositories). Otherwise we took the most
  recently updated tag among the first 100 Docker Hub returns (174).
- **Skipped when no tag qualified.** A repository with neither was skipped. The 1,000th tag came from place 1,229
  on the list.
- **What that covers.** The repositories range from about 39 million to 24 billion lifetime pulls (median: 97
  million); 79 are Docker Official Images.
- **linux/amd64 only.** We read the image configuration of 966 of the 1,000; the other 34 had no linux/amd64 image
  we could read. We downloaded no layers and ran nothing.

Of the 966, three had ONBUILD triggers, 0.31%; two of those had ONBUILD RUN, 0.21%. The triggers we found were of
three kinds:

- an `ONBUILD ENV` that marks images built from the base as derived, not the original;
- `ONBUILD COPY` of files from your build context, then an `ONBUILD RUN` that builds with them: the builder-image
  use the Docker reference describes;
- an `ONBUILD RUN` whose "command" is a licence notice saying the image may not be reused.

We checked the same 1,000 tags again 35 days later, on 13 December. About a third of them (339 of the 966 we could
read in November, 35%) now pointed to a different image. Triggers had changed too, though not the way this post warns
about: the image with the `ONBUILD ENV` trigger had moved to a version without it, so 2 of 975 readable images
(0.21%) still had triggers, both with ONBUILD RUN. None of the 339 new images had gained a trigger.

We also looked by the year a repository was created, counting only repositories in Docker Hub's top 10,000 and
choosing the tag the same way. Of those created in 2017, 5 of the 1,554 we could read had triggers (0.32%); of
those created in 2018, 1 of 1,704 (0.06%); of those created in 2026, none of 54 (nor 2 more we checked by hand).
Each of those six images had an ONBUILD RUN. The 2018 figure is lower, but with 5 and 1 hits these numbers are too
small to call a trend.

This is a sample, not a census: one tag per repository, ranked by the repository's lifetime pulls rather than by
how often that tag is used today. Rare also means that most teams have never built on an image with triggers
and aren't looking for one, and nothing in their Dockerfile or pipeline would show one arriving.

## Checks that work with any tool

ctrsp's ONBUILD handling covers one case. Case 1, a plain ENV change, goes through every build tool unchanged. These
checks cover both, with `docker` or `ctrsp`.

![Four steps: pin by digest (ctrsp build --strict), an update pull request to the new digest, read the new digest's OnBuild list, diff Env between old and new. Below, for 21.4 to 21.6: the OnBuild list shows COPY, RUN and the two ENV triggers but not the JAVA_TOOL_OPTIONS change; the Env diff shows MaxRAMPercentage 75 to 25 but not the ONBUILD ENV changes. Run both.](blog-onbuild-before-the-pin.png)

### 1. Pin the base by digest

A digest names one exact image; a tag names whatever was pushed last.

```dockerfile
FROM registry.example.com/platform/java-base:21@sha256:52fab47244bd...
```

With the `:21` tag already on 21.6, we built the pinned Dockerfile with `docker build`: it got 21.4's environment
(`MaxRAMPercentage=75`, no proxy) and no triggers ran. `ctrsp build --strict` makes the pin a rule: it refuses any
`FROM` without a digest.

```console
$ ctrsp build --strict --push=registry.example.com/payments/financialweb04:1.4.2 .
Dockerfile:1:1: FROM registry.example.com/platform/java-base:21 is not pinned by digest (strict mode)
...
```

Base updates now arrive as a one-line change in your repository, which is where the next two checks run.

### 2. Look at the new base image's triggers before you move the pin

Pulling an image doesn't run its triggers; only a build that uses it as a base does. So pull both versions and read
their configuration:

```console
$ OLD=registry.example.com/platform/java-base:21@sha256:52fab47244bd...
$ NEW=registry.example.com/platform/java-base:21@sha256:8d2f59918f11...
$ docker pull -q "$OLD"; docker pull -q "$NEW"
$ docker image inspect --format '{{json .Config.OnBuild}}' "$OLD"
null
$ docker image inspect --format '{{range .Config.OnBuild}}{{println .}}{{end}}' "$NEW"
COPY . /opt/platform/ctx/
RUN /opt/platform/bin/build-hook.sh
ENV HTTPS_PROXY=proxy.platform.internal:3128
ENV PATH=/opt/platform/bin:$PATH
```

`null` means no triggers. Anything else deserves a look before the pin moves; a CI step can fail the update pull
request when the list is not empty.

### 3. Diff the environment between the two digests

```console
$ diff <(docker image inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$OLD") \
       <(docker image inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$NEW")
7c7
< JAVA_TOOL_OPTIONS=-XX:MaxRAMPercentage=75
---
> JAVA_TOOL_OPTIONS=-XX:MaxRAMPercentage=25 -Duser.timezone=UTC
```

Note what this diff does not show: the `HTTPS_PROXY` and `PATH` changes. They are ONBUILD triggers, not part of the
base image's own environment yet; they only appear in the image your build produces. Run check 2 and check 3
together.

## Conclusion

ONBUILD triggers are rare in popular Docker Hub images: about 3 in 1,000. That is no reason to stop checking for
them; it is the reason to automate the check. Nobody reads a build log for something they have never seen, and a
team that has never met an ONBUILD trigger won't notice the day one arrives under a tag they already trust.

The number that matters more is the other one: about a third of these popular tags (339 of 966) pointed to a
different image after 35 days. Each of those moves can bring a new environment, as `JAVA_TOOL_OPTIONS` did in our
example, and now and then new build steps. Most of the time the new image is exactly what you want: fixes, updates,
a newer runtime. The point is to know when it changes and what changed.

In our view, a feature this seldom used in popular public images carries more reach than it needs. With one
`ONBUILD RUN`, a base image adds a build step to every build on top of it, without any change on the other side.
We think `docker build` would serve its users better with an option to turn inherited triggers off, or to accept
only some kinds, such as ENV. Docker could go further and deprecate ONBUILD, as it did with MAINTAINER, while
keeping it working for the images that depend on it. That is Docker's decision to make; ONBUILD is documented and
does what it says.

Docker runs what a base image asks for, as its documentation says; for a tool that runs `RUN`, that is a reasonable
default. ctrsp builds file-only images with nothing executed, and tells you when a base image asks for more. With
either tool, pin the base by digest, and make moving the pin a reviewed change in which someone reads the new
image's `OnBuild` list and its `Env` diff.

ctrsp is in public beta; see the [install page](install.html). If a base image you use has ONBUILD triggers that
ctrsp handles differently from `docker build`, tell us with `ctrsp feedback` or an issue on
[GitHub](https://github.com/D41a14n/ContainerSplice).
