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
| `cache` | off | A shared cache server for `actions/cache`. See [Cache](#cache). |
| `cache.size` | `10Gi` | Size of the cache volume |
| `cache.storageClassName` | cluster default | Storage class of the cache volume |
| `cache.resources` | | Resources of the cache server |
| `cache.nodeSelector`, `cache.tolerations` | | Scheduling of the cache server pod |
| `template` | | Pod template merged into every runner pod. See [Pod template](#pod-template). |

## Labels

A label has a name and says where the job runs:

- `docker:docker://node:24-bookworm`: run jobs with `runs-on: docker` in a `node:24-bookworm` container
- `native:host`: run jobs with `runs-on: native` directly in the runner container ([host mode](container-modes.md#host))

A waiting job is served by the scale set only if **every** label in its `runs-on` is one of the scale set's label names. Forgejo filters jobs the same way.

## Runner config

`config` is passed to forgejo-runner as its config file, for settings such as job timeouts or container options:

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

## Cache

Each runner pod lives for one job, so without help `actions/cache` (and the actions built on it, such as `setup-go` or `setup-node` with caching on) finds nothing to restore. With `cache` set, the operator runs a cache server for the scale set, on a volume that outlives the runners:

```yaml
spec:
  cache:
    size: 20Gi
```

`cache: {}` turns it on with the defaults. The operator creates, all named `<scale set>-cache`:

- a Deployment running forgejo-runner's own `cache-server`, from `runnerImage`, as one replica
- a PersistentVolumeClaim of `cache.size`
- a Service, and a NetworkPolicy that admits only the scale set's runner pods
- a Secret holding the secret shared by the server and the runners

Each runner signs its cache requests with the shared secret and the repository the job belongs to. The server keeps entries apart per repository, and runs from pull requests cannot overwrite the entries their base branch uses. Job containers never see the secret.

Things to know:

- **Eviction is by age only.** The server removes entries unused for 7 days, or created more than 30 days ago. It has no size limit: when the volume is full, saving fails (a warning in the job, which goes on) until entries expire. Size the volume for a week of caches, or grow it: raising `cache.size` expands the volume if its storage class allows expansion.
- **One server per scale set**, shared by every repository the set serves.
- **Turning it off deletes the cache objects**, the volume and its entries included. So does deleting the scale set.
- The `CacheReady` [condition](#status) says whether the server is available. Runners don't wait for it: while it is down, restoring misses and saving warns.

Settings in a [`config`](#runner-config) `cache` section are kept, except `external_server` and the secret, which the operator sets.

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
| `conditions` | `Ready`: Forgejo is reachable and the token works. `CacheReady` (with a [cache](#cache) only): the cache server is available. |

The same counts are exported as Prometheus [metrics](metrics.md), along with runner startup and job queue times.

## Labels on created objects

| Label | Value |
|---|---|
| `actions.duchaine.dev/scale-set` | name of the RunnerScaleSet |
| `actions.duchaine.dev/ephemeral-runner` | name of the EphemeralRunner |
| `actions.duchaine.dev/template-hash` | hash of the settings the runner was built from |
| `actions.duchaine.dev/cache-server` | name of the RunnerScaleSet, on its cache server pod |

EphemeralRunners created for a job also carry the annotation `actions.duchaine.dev/job-first-seen`: when the scale set first saw the job waiting, used for the `job_queue_seconds` [metric](metrics.md).
