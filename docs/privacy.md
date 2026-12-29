# Privacy note: usage reports and feedback

Applies to: ctrsp beta releases. Last updated: 2026-12-29.

ctrsp can send short usage reports to the ContainerSplice maintainers. They help us see which Dockerfile instructions
people use and where builds fail during the beta. Usage reports are **off unless you turn them on**.

## Summary

- Off by default. Nothing is sent unless you say yes.
- ctrsp asks once. If you do not answer, the answer is no.
- ctrsp asks and sends only when its input and error output are a terminal; never in CI.
- A report holds no paths, file names, image names, registries, Dockerfile contents, environment variables or user
  names.
- You can check, turn on or turn off reports at any time.

## How you are asked

On the first interactive run, ctrsp asks once whether it may send usage reports, with the answer `[y/N]`. It waits
10 seconds. No answer counts as **no**. ctrsp remembers your answer, yes or no, and does not ask again, unless
reports gain new fields.

When a new version of ctrsp adds fields to the report, it asks the same question again and sends nothing until you
say yes. A no, or no answer within 10 seconds, turns reports off. Each report carries a `schema` version number, so
we know which fields it holds.

ctrsp asks, and sends reports, only when its standard input and standard error are both a terminal. In CI it never
asks and never sends.

## Turning reports on or off

```
ctrsp telemetry show    # shows the setting, your install ID and the report ctrsp would send
ctrsp telemetry on      # turns reports on
ctrsp telemetry off     # turns reports off
```

Setting the environment variable `CTRSP_TELEMETRY=0` turns reports off for that run, whatever the saved setting is.

## What a report contains

Only these fields:

| Field | Example |
| --- | --- |
| Report schema version | `1` |
| ctrsp version | `0.9.0-beta.1` |
| Operating system | `linux` |
| CPU type | `amd64` |
| Command | `build` |
| Names of the Dockerfile instructions used | `FROM`, `COPY`, `ENV` |
| Names of the ctrsp command-line flags used (names only, no values) | `f`, `build-arg` |
| Output type | OCI layout or registry push |
| Duration in milliseconds | `1800` |
| Exit code | `0` |
| Error class, if the command failed | `run-not-supported` |
| Install ID | a random ID created on your machine |
| Dockerfile skeleton | see below |

The install ID is a random value. It is not derived from your machine, account or network. It lets us count repeated
reports from one installation. Each stored report contains the install ID, but the ID does not tell us who you are.
`ctrsp telemetry off` deletes the install ID from your machine; if you turn reports on again later, ctrsp creates a
new, unrelated ID.

### The Dockerfile skeleton

Each report also holds a skeleton of the Dockerfile: the instructions in order, with the names of their Dockerfile
flags (such as `--chown`), and every value replaced by a placeholder, stage names included. It also holds the number
of build stages. Instructions that ctrsp refuses (for example `RUN`) are marked with their error class.

Example. This Dockerfile:

```
FROM example.com/base@sha256:4f1c... AS app
COPY --chown=app:app ./dist /srv/app
ENV PORT=8080
RUN make
```

becomes this skeleton:

```
FROM <image>@<digest> AS <name>
COPY --chown=<v> <src> <dst>
ENV <e1>=<v>
RUN <cmd> ! run-not-supported
```

The skeleton contains no names, paths, values or comments.

## What is never collected

- File paths, file names or directory names
- Image names, tags, digests or registry addresses
- Dockerfile contents (other than the skeleton above), values, arguments or comments
- Environment variables
- User names, host names or account names
- IP addresses: the receiving server does not store them. It keeps no access logs, and the function that receives
  a report never logs the request. As with any network connection, the server sees the address while the request is
  received.

## Where reports go

Reports are sent over HTTPS to `t.beta.containersplice.org`, a service run by the ContainerSplice maintainers on
Amazon Web Services (AWS), and stored in Amazon S3. Where a report is stored is chosen by DNS geolocation (Amazon
Route 53): it follows the location of your DNS resolver, or of your network when the resolver passes that on, not
where you are:

- from Europe: Frankfurt, Germany (AWS region eu-central-1). "Europe" here is the continent as Route 53 defines it:
  the EU and EEA, the United Kingdom and Switzerland, and also Russia, Belarus, Ukraine and the European part of
  Turkey;
- from anywhere else: the United States (AWS region us-east-1).

So a user in Europe whose DNS resolver, VPN or proxy is outside Europe may have reports stored in the United
States. Files sent with `ctrsp feedback --attach` follow the same routing. AWS processes the data for us as a hosting
provider. No third-party analytics service receives them.

ctrsp sends reports through the proxy set in your `HTTPS_PROXY` / `HTTP_PROXY` environment variables, if any.

**Retention:** reports are kept for two years and then deleted.

## Version check

`ctrsp version --check` asks our download host (`get.beta.containersplice.org`) for the newest version. It is a plain
download of one small file, sent only when you run that command: no install ID, no version and nothing about your builds.
As for every download, the host's access logs record the request: time, file, the user agent `ctrsp` and your IP
address. They are deleted after 30 days.
`ctrsp version` without `--check`, and every build, never make this request.

## Sending a full Dockerfile (feedback)

`ctrsp feedback` opens GitHub Discussions in your browser, where you can write to us. GitHub's own privacy terms
apply to what you post there, and posts are public. An attached Dockerfile (below) is different: it never goes to
GitHub.

To share a full Dockerfile, run:

```
ctrsp feedback --attach Dockerfile
```

ctrsp shows you the file and asks `send this? [y/N]`, every time. Nothing is sent unless you answer yes. After a
build that ctrsp refuses, it prints this command as a hint; it never sends the file by itself.

An attached Dockerfile goes only to our server (`t.beta.containersplice.org`), never to GitHub. We handle it as a
support case and keep it for at most one year. Check the file for
secrets and personal data before you send it.

## Contact and your rights

**Contact:** `maintainers@containersplice.org`.

Reports hold no names, paths or IP addresses, so the install ID does not tell us who you are. To stop sending
reports and remove the install ID from your machine, run `ctrsp telemetry off`.

To have your reports deleted, run `ctrsp telemetry show`, copy your install ID, and send it to the address above
before you run `ctrsp telemetry off` (which deletes the ID). We delete the reports that carry that ID in both
regions. For questions, or about an attached Dockerfile, write to the same address.

## Changes to this note

Changes to this note are made in the public repository.
