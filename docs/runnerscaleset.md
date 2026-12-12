# RunnerScaleSet

A `RunnerScaleSet` is a pool of ephemeral runners that serve one set of labels at one Forgejo scope. The operator polls Forgejo for waiting jobs that the labels can serve and starts one [`EphemeralRunner`](ephemeralrunner.md) per job, up to `maxRunners`.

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
      kind: Organization
      owner: my-org
    tokenSecretRef:
      name: forgejo-token
  labels:
    - "docker:docker://node:24-bookworm"
    - "ubuntu-latest:docker://ghcr.io/catthehacker/ubuntu:act-latest"
  minRunners: 0
  maxRunners: 10
  dind:
    mtu: 1450
```

## How it scales

Every `pollInterval`, the operator asks Forgejo for the scope's active jobs and:

- **Starts one runner per waiting job** it can serve, bound to that job: Forgejo gives the runner that job and no other. The oldest jobs come first, and the set never runs more than `maxRunners` runners at once. Jobs beyond that wait for a runner to finish.
- **Keeps `minRunners` idle runners** that take any job they can serve. They save the pod start-up time, at the cost of pods waiting around.
- **Deletes finished runners.** Succeeded runners go at once. Failed ones stay for an hour so you can look at them (see [EphemeralRunner](ephemeralrunner.md#debugging)).
- **Cleans up runners that lost their job:** for example when the job was cancelled, or an idle runner took it first.

Changing the spec applies to new runners. Idle runners are replaced. Runners already bound to a job keep the settings they started with.

Deleting a `RunnerScaleSet` deletes its runners and their Forgejo registrations.

The name of a `RunnerScaleSet` can be at most 46 characters long: runner names are built from it.

## Spec fields

| Field | Default | Description |
|---|---|---|
| `forgejo.url` | required | URL of the Forgejo instance |
| `forgejo.scope.kind` | `Instance` | `Instance`, `Organization`, `User` or `Repository`. See [Getting started](getting-started.md#create-a-forgejo-token) for the token each one needs. |
| `forgejo.scope.owner` | | Organization name (`Organization`) or repository owner (`Repository`) |
| `forgejo.scope.repository` | | Repository name (`Repository` only) |
| `forgejo.tokenSecretRef.name` | required | Secret holding the Forgejo access token |
| `forgejo.tokenSecretRef.key` | `token` | Key in that Secret |
| `forgejo.caBundleRef` | | ConfigMap key with a PEM CA bundle, for an instance behind a private CA. Trusted by the operator and the runner, on top of the system CAs. |
| `labels` | required | Labels in forgejo-runner form: `name:docker://image` or `name:host` |
| `minRunners` | `0` | Idle runners to keep waiting for work |
| `maxRunners` | `10` | Most runners (idle and busy) at once |
| `pollInterval` | `10s` | How often Forgejo is asked for waiting jobs |
| `runnerImage` | `code.forgejo.org/forgejo/runner:13.3.0` | forgejo-runner image (12.8 or newer) |
| `containerMode` | `DinD` | `DinD` or `Host`. See [Container modes](container-modes.md). |
| `dind.image` | `docker:29-dind` | dind sidecar image |
| `dind.mtu` | | MTU of dockerd's bridges; set it to your pod network's MTU when it is below 1500 |
| `dind.resources` | | Resources of the dind sidecar |
| `config` | | A forgejo-runner [config file](#runner-config) |
| `template` | | Pod template merged into every runner pod. See [Pod template](#pod-template). |

## Labels

A label has a name and says where the job runs:

- `docker:docker://node:24-bookworm`: run jobs with `runs-on: docker` in a `node:24-bookworm` container
- `native:host`: run jobs with `runs-on: native` directly in the runner container ([host mode](container-modes.md#host))

A waiting job is served by the scale set only if **every** label in its `runs-on` is one of the scale set's label names. Forgejo filters jobs the same way.

## Runner config

`config` is passed to forgejo-runner as its config file, for settings such as job timeouts, cache, or container options:

```yaml
spec:
  config: |
    runner:
      timeout: 1h
    container:
      privileged: true      # let jobs run docker-in-docker themselves
      valid_volumes:
        - "**"
```

Leave out the `server` section: the operator gives each runner its connection settings on the command line. Run `forgejo-runner generate-config` for every option.

## Pod template

`template` is merged into every runner pod. Use it for scheduling, resources, and extra volumes:

```yaml
spec:
  template:
    metadata:
      labels:
        team: infra
    spec:
      nodeSelector:
        kubernetes.io/arch: amd64
      tolerations:
        - key: ci
          operator: Exists
      containers:
        - name: runner          # merged with the operator's runner container
          resources:
            requests: { cpu: 500m, memory: 1Gi }
```

A container named `runner` is merged with the operator's runner container. Its image, env, volume mounts, resources and security context apply to the runner itself. The operator always sets the command, and it adds its own volumes, the dind sidecar, and the labels below.

Runner pods get `restartPolicy: Never`, and no service account token unless the template asks for one.

## Status

```console
$ kubectl get runnerscalesets
NAME    MIN   MAX   WAITING   RUNNERS   RUNNING   READY   AGE
linux   0     10    2         3         1         True    5m
```

| Field | Description |
|---|---|
| `waitingJobs` | Waiting jobs the scale set can serve, as of the last poll |
| `currentRunners` | EphemeralRunners that exist |
| `idleRunners` | Runners started that have no job yet |
| `runningRunners` | Runners running a job |
| `lastPollTime` | When Forgejo was last polled |
| `conditions` | `Ready`: Forgejo is reachable and the token works |

## Labels on created objects

| Label | Value |
|---|---|
| `actions.duchaine.dev/scale-set` | name of the RunnerScaleSet |
| `actions.duchaine.dev/ephemeral-runner` | name of the EphemeralRunner |
| `actions.duchaine.dev/template-hash` | hash of the settings the runner was built from |
