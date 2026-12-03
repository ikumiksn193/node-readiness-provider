# Contributing

Thanks for your interest in node-readiness-provider!

## Development setup

Prerequisites: Go (see `go.mod` for the version), `make`, and for the demos a
container runtime plus [kind](https://kind.sigs.k8s.io/).

```bash
make test            # envtest unit tests (regenerates manifests first)
go test -race ./...  # race detector
make lint            # golangci-lint
```

Tool binaries (controller-gen, kustomize, setup-envtest, golangci-lint) are
downloaded into the gitignored `bin/` directory on first use.

## Project layout

This is a standard [Kubebuilder](https://book.kubebuilder.io) project:

- `api/v1alpha1/` — the `NodeReadinessCheck` CRD types. After editing, run
  `make manifests generate`.
- `internal/controller/` — the Node and NodeReadinessCheck reconcilers.
- `internal/readiness/` — pure evaluation logic (no API calls); prefer adding
  logic here where possible.
- `hack/demo/ab/` — reproducible before/after demos on kind, and the Python
  generators for the SVG figures in `docs/images/` (never edit the SVGs by
  hand; edit the generator and regenerate).
- `docs/scale-testing.md` — the KWOK 5,000-node test recipe.

## Pull requests

- Keep changes focused; one logical change per PR.
- `make test`, `go test -race ./...` and `make lint` must pass.
- New behavior needs a test. The envtest suite in `internal/controller/`
  shows the patterns (including API-error injection via interceptors).
- Follow the [Kubernetes logging message style](https://github.com/kubernetes/community/blob/master/contributors/devel/sig-instrumentation/logging.md#message-style-guidelines).

## Reporting issues

Use GitHub issues for bugs and feature requests. For security problems, see
[SECURITY.md](SECURITY.md).
