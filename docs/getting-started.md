# Getting started

## Install the operator

```bash
helm install forgejo-runner-operator oci://ghcr.io/duchaineo1/forgejo-runner-operator \
  --namespace forgejo-runner-operator --create-namespace
```

This installs the CRDs and the controller. Chart values are documented in [`dist/chart/values.yaml`](https://github.com/duchaineo1/forgejo-runner-operator/blob/main/dist/chart/values.yaml).

## Create a Forgejo token

The operator registers and deletes runners through the Forgejo API. Forgejo only lets the **owner** of a scope manage its runners: collaborators get `403 user should be the owner of the repo`, even with admin rights. Create the access token (**Settings → Applications → Access tokens**) as that owner:

| Scope | Runners serve | Token owner | Token permission |
|---|---|---|---|
| `Repository` | one repository | the repository's owner (for an organization's repository, an owner of the organization) | `write:repository` |
| `Organization` | every repository of an organization | an owner of the organization | `write:organization` |
| `User` | every repository of the token's user | that user | `write:user` |
| `Instance` | the whole instance | a site administrator | `write:admin` |

So far only the `Repository` scope has been tested end to end. The permissions in the other rows follow Forgejo's token permission model.

Store the token in a Secret in the namespace the runners will run in:

```bash
kubectl create namespace ci
kubectl -n ci create secret generic forgejo-token --from-literal=token=<token>
```

The token is read only by the operator. It never goes into runner pods.

## Create a runner scale set

```yaml
apiVersion: actions.duchaine.dev/v1alpha1
kind: RunnerScaleSet
metadata:
  name: linux
  namespace: ci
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
```

Then use the label in a workflow:

```yaml
# .forgejo/workflows/hello.yml
on: [push]
jobs:
  hello:
    runs-on: k8s
    steps:
      - uses: actions/checkout@v4
      - run: echo "Hello from $(hostname)"
```

Push it and watch a runner come and go:

```bash
kubectl -n ci get runnerscaleset,ephemeralrunners,pods -w
```

!!! note
    Until the `RunnerScaleSet` controller lands, you can create an [`EphemeralRunner`](ephemeralrunner.md#creating-one-by-hand) by hand to try out the runner lifecycle.

!!! tip "Pick labels no other runner has"
    Forgejo gives a job to any runner whose labels cover its `runs-on`. If a static runner on the same scope also advertises `k8s`, it can take the job first.

## Overlay networks

If your pod network's MTU is below 1500 (VXLAN overlays such as flannel's default use 1450), set it for the dind sidecar. Otherwise large downloads inside job containers stall:

```yaml
spec:
  dind:
    mtu: 1450
```

See [Container modes](container-modes.md).
