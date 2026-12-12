# Getting started

## Create a Forgejo token

The operator registers and deletes runners through the Forgejo API. Create an access token (**Settings → Applications → Access tokens**) with the permission that matches the scope you register runners at:

| Scope | Runners serve | Token permission |
|---|---|---|
| `Repository` | one repository | `write:repository`, by a user with admin rights on the repository |
| `Organization` | every repository of an organization | `write:organization`, by an organization owner |
| `User` | every repository of the token's user | `write:user` |
| `Instance` | the whole instance | `write:admin`, by a site administrator |

So far only the `Repository` scope has been tested end to end. The other rows follow Forgejo's token permission model.

Store it in a Secret in the namespace the runners will run in:

```bash
kubectl create namespace ci
kubectl -n ci create secret generic forgejo-token --from-literal=token=<token>
```

The token is read only by the operator. It never goes into runner pods.

## Install the operator

There is no release yet, so run it from a clone of the repository. This installs the CRDs and runs the controller locally against your current kubeconfig:

```bash
git clone https://github.com/duchaineo1/forgejo-runner-operator
cd forgejo-runner-operator
make install   # CRDs
make run       # controller, in the foreground
```

A Helm chart will come with the first release.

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
