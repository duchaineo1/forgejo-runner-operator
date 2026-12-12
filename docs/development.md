# Development

## Prerequisites

- Go (the version in `go.mod`)
- Docker, for image builds and the e2e tests
- [kind](https://kind.sigs.k8s.io/), for the e2e tests
- Helm, for chart changes

Run `make help` for every target.

## Build and test

```bash
make test        # unit and envtest tests (downloads envtest binaries on first run)
make lint        # golangci-lint, the version pinned in the Makefile
make test-e2e    # builds the image and runs the e2e suite in a kind cluster
```

The controller tests run against envtest and a fake Forgejo API (`internal/controller/fakeforgejo_test.go`). The Forgejo client has its own tests in `internal/forgejo`.

## Changing the API

After editing `api/v1alpha1`:

```bash
make manifests generate                   # CRDs, RBAC, deepcopy
kubebuilder edit --plugins=helm/v1-alpha  # copy CRDs and RBAC into dist/chart
```

The Helm plugin only refreshes the CRD and RBAC files in `dist/chart`. It leaves files that were edited by hand alone, such as `templates/manager/manager.yaml`. CI checks that the chart CRDs match `config/crd/bases`.

## Running against a real Forgejo

You don't need an image to try a change on a cluster. Install the CRDs and run the controller from your machine against your current kubeconfig:

```bash
make install   # CRDs
make run       # controller, in the foreground
```

Then create a token Secret and an [`EphemeralRunner`](ephemeralrunner.md#creating-one-by-hand) or a [`RunnerScaleSet`](runnerscaleset.md). A throwaway repository, with a label no other runner has, keeps test jobs away from your real runners.

If the operator is also installed from the chart in that cluster, scale its deployment to zero first, so the two controllers don't both reconcile.

## Pull requests

- PR titles follow [Conventional Commits](https://www.conventionalcommits.org/) (`feat: ...`, `fix(controller): ...`). PRs are squash-merged, and the title decides the next release's version bump: `feat` bumps the minor version, `!` or `BREAKING CHANGE` the major, anything else the patch.
- Releases are cut automatically every night when something that ships (code, CRDs, chart, image) changed since the last tag.
