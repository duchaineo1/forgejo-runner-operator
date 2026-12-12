# forgejo-runner-operator

[![Unit Tests](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/test.yml/badge.svg?branch=main&event=push)](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/test.yml)
[![E2E Tests](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/e2e.yml/badge.svg?branch=main&event=push)](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/e2e.yml)
[![Lint](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/lint.yml/badge.svg?branch=main&event=push)](https://github.com/duchaineo1/forgejo-runner-operator/actions/workflows/lint.yml)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)

A Kubernetes operator that runs [Forgejo Actions](https://forgejo.org/docs/latest/user/actions/) jobs in ephemeral pods, one fresh pod per job, inspired by GitHub's [actions-runner-controller](https://github.com/actions/actions-runner-controller).

> **Status: early development.** Scaling from the job queue works against Forgejo 15, but the API is `v1alpha1` and may still change.

**Documentation: https://duchaineo1.github.io/forgejo-runner-operator/**

## Install

```bash
helm install forgejo-runner-operator oci://ghcr.io/duchaineo1/forgejo-runner-operator \
  --namespace forgejo-runner-operator --create-namespace
```

Requires Forgejo >= 15.0 and Kubernetes >= 1.29. Then follow [Getting started](https://duchaineo1.github.io/forgejo-runner-operator/getting-started/).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) and the [development guide](https://duchaineo1.github.io/forgejo-runner-operator/development/).

## License

Apache License 2.0. See [LICENSE](LICENSE).
