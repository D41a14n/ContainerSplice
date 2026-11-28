# Contributing to ContainerSplice

Thanks for helping. By participating you agree to the [Code of Conduct](CODE_OF_CONDUCT.md).

## Workflow

1. Branch from `main` (`<username>/<topic>`) and open a pull request using `.github/pull_request_template.md`.
2. Keep the change small and about one concern. Add or update tests; update the docs if behaviour changes.
3. CI must be green.
4. Maintainers review the pull request. An accepted change is applied in the maintainers' development repository,
   reviewed there as usual, and published with the next sync; you are credited with a `Co-authored-by` line.

## Sign-off (DCO)

Every commit must carry a `Signed-off-by` line certifying the [Developer Certificate of Origin 1.1](https://developercertificate.org/):
use `git commit -s`. Contributions are licensed under Apache-2.0 (see LICENSE). Do not submit code you do not have the right to
contribute. New dependencies must use a permissive licence (Apache-2.0, MIT, BSD, ISC, or MPL-2.0 unmodified); GPL, AGPL,
SSPL, BUSL and other source-available licences are not accepted.

## Go style

- Format with `gofmt` (CI enforces it); run `go vet` and `go test ./...` before pushing.
- Follow Effective Go and the Go Code Review Comments. Wrap errors with `%w`, no panics in library code, accept `context.Context`.
- Reuse go-containerregistry before writing custom code. Unsupported Dockerfile instructions must fail with a clear error, never be silently ignored.
- New dependencies need a licence check (policy above) and mention in the PR.

## Claims

Do not add speed, safety or reproducibility claims to code comments or docs unless a test or published, reproducible data backs them.
