# Security Policy

## Reporting a vulnerability

Please report vulnerabilities **privately** through GitHub security advisories:
<https://github.com/D41a14n/ContainerSplice/security/advisories/new> (the repository's **Security** tab,
**Report a vulnerability**). See GitHub's guide to
[privately reporting a vulnerability](https://docs.github.com/en/code-security/security-advisories/guidance-on-reporting-and-writing-information-about-vulnerabilities/privately-reporting-a-security-vulnerability).
Do not open a public issue, PR, or discussion for a suspected vulnerability.

Include: affected version/commit, a description and impact, reproduction steps or a proof of concept, and any suggested fix.

## What to expect

- Acknowledgement within 5 business days.
- An initial assessment within 10 business days, then updates at least every 14 days.
- Coordinated disclosure: we ask for up to 90 days to ship a fix before public details; we credit reporters who want credit.
- Fixes are released as patch versions with a published GitHub security advisory (and a CVE where appropriate), listed at
  <https://github.com/D41a14n/ContainerSplice/security/advisories>.

## Scope

In scope: the `ctrsp` CLI and library code in this repository, including Dockerfile/Containerfile parsing, layer
construction (path traversal, symlink and tar handling, permission handling), registry authentication/credential handling,
and digest verification. Out of scope: vulnerabilities in third-party base images or dependencies (report upstream; tell us too
if we are affected), and issues needing an already-compromised build host.

## Supported versions

Pre-1.0: only the latest release receives security fixes.
