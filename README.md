# forgejo-runner-operator

A Kubernetes operator that runs [Forgejo Actions](https://forgejo.org/docs/latest/user/actions/) jobs in ephemeral pods, one fresh pod per job, scaled from Forgejo's job queue. Inspired by GitHub's [actions-runner-controller](https://github.com/actions/actions-runner-controller).

> Status: early design. Not usable yet.

Requires Forgejo >= 15.0 and forgejo-runner >= 12.8.

```yaml
apiVersion: actions.duchaine.dev/v1alpha1
kind: RunnerScaleSet
metadata:
  name: linux
spec:
  forgejo:
    url: https://code.example.com
    scope:
      kind: Organization
      owner: infra
    tokenSecretRef:
      name: forgejo-token
  labels:
    - "docker:docker://ghcr.io/catthehacker/ubuntu:act-latest"
    - "ubuntu-latest:docker://ghcr.io/catthehacker/ubuntu:act-latest"
  maxRunners: 5
  dind:
    mtu: 1450
```

See [docs/design.md](docs/design.md) for how it works.

## License

Apache License 2.0.
