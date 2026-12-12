# forgejo-runner-operator

[![Tests](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/test.yml/badge.svg?branch=main&event=push)](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/test.yml)
[![E2E Tests](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/test-e2e.yml/badge.svg?branch=main&event=push)](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/test-e2e.yml)
[![Lint](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/lint.yml/badge.svg?branch=main&event=push)](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/lint.yml)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)

A Kubernetes operator that runs [Forgejo Actions](https://forgejo.org/docs/latest/user/actions/) jobs in ephemeral pods, inspired by GitHub's [actions-runner-controller](https://github.com/actions/actions-runner-controller).

- **One fresh pod per job**: a clean environment every time, gone when the job ends
- **Scaled from the job queue**: runners start when jobs wait, from `minRunners` (zero by default) to `maxRunners`
- **Short-lived credentials**: each runner is registered for one job and its token dies with it
- **Job-bound runners**: each runner is created for one job, so a runner can't take a job meant for a different label set

> **Status: early development.** The runner lifecycle works against Forgejo 15. The scale set controller is in progress, and there is no release yet.

Requires Forgejo >= 15.0, forgejo-runner >= 12.8 and Kubernetes >= 1.29.

## Quick start

```bash
kubectl create secret generic forgejo-token --from-literal=token=<forgejo-token>

kubectl apply -f - <<'YAML'
apiVersion: actions.duchaine.dev/v1alpha1
kind: RunnerScaleSet
metadata:
  name: linux
spec:
  forgejo:
    url: https://code.example.com
    scope:
      kind: Repository
      owner: my-org
      repository: my-repo
    tokenSecretRef:
      name: forgejo-token
  labels:
    - "k8s:docker://node:24-bookworm"
  maxRunners: 5
YAML
```

Then use `runs-on: k8s` in a workflow.

## Documentation

Full docs: **https://duchaineo1.github.io/forgejo-runner-operator/**

- [Getting started](docs/getting-started.md)
- Resources: [RunnerScaleSet](docs/runnerscaleset.md), [EphemeralRunner](docs/ephemeralrunner.md)
- [Container modes](docs/container-modes.md): Docker-in-Docker or host
- [Design](docs/design.md): architecture and decisions
- [Examples](examples/)

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Run `make help` for available targets.

## License

Apache License 2.0. See [LICENSE](LICENSE).
