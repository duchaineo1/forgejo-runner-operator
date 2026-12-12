# EphemeralRunner

An `EphemeralRunner` is one runner registered in Forgejo and the pod that runs **at most one job** with it. [`RunnerScaleSet`](runnerscaleset.md)s create them, and you normally only read them. Until the RunnerScaleSet controller lands, you can [create one by hand](#creating-one-by-hand).

```console
$ kubectl get ephemeralrunners
NAME          SCALE SET   JOB    RUNNER        PHASE       AGE
linux-7k2qz   linux       1857   linux-7k2qz   Running     40s
linux-x9d4m   linux       1856   linux-x9d4m   Succeeded   2m
```

## Lifecycle

```mermaid
stateDiagram-v2
    [*] --> Pending
    Pending --> Registered: ephemeral runner registered,\npod created
    Registered --> Running: Forgejo assigned the job
    Running --> Succeeded: runner exited 0
    Registered --> Failed: pod failed or deleted
    Running --> Failed: runner exited non-zero,\nor pod deleted
    Succeeded --> [*]
    Failed --> [*]
```

1. **Register.** The operator registers an ephemeral runner at the scale set's scope. The runner's token goes into a Secret named after the EphemeralRunner, which the EphemeralRunner owns.
2. **Start the pod.** The pod runs `forgejo-runner one-job --wait`. If the runner was created for a specific job, it also gets `--handle`, and Forgejo then hands it that job attempt or nothing.
3. **Run the job.** Forgejo assigns the job, and the operator sees the runner go `active`.
4. **Finish.** The runner exits after the job. The dind sidecar is stopped and the pod completes. Forgejo deletes the ephemeral registration itself.
5. **Clean up.** On deletion, a finalizer deletes the Forgejo registration if it still exists, for example when the runner never got a job.

## Status

| Field | Description |
|---|---|
| `phase` | `Pending`, `Registered`, `Running`, `Succeeded` or `Failed` |
| `reason`, `message` | Why the phase last changed |
| `runnerId`, `runnerUuid`, `runnerName` | The registration in Forgejo |
| `podName` | The runner pod |
| `conditions` | `Degraded` while Forgejo cannot be reached or refuses the registration |

## Debugging

```bash
kubectl describe ephemeralrunner linux-7k2qz       # phase, reason, events
kubectl logs linux-7k2qz -c runner                 # forgejo-runner output
kubectl logs linux-7k2qz -c dind                   # dockerd (DinD mode)
```

A runner that stays `Registered` while its job waits is normal when the job is held back by a [concurrency group](https://forgejo.org/docs/latest/user/actions/reference/#concurrency). Forgejo reports such jobs as `waiting`, and the runner keeps asking until Forgejo releases the job.

## Creating one by hand

To try the runner lifecycle without a scale set, create an EphemeralRunner directly. With no `jobHandle`, it takes any job its labels can serve:

```yaml
apiVersion: actions.duchaine.dev/v1alpha1
kind: EphemeralRunner
metadata:
  name: try-me
  namespace: ci
spec:
  scaleSetName: manual
  templateHash: manual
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
```

It accepts every [RunnerScaleSet runner field](runnerscaleset.md#spec-fields) except `minRunners`, `maxRunners` and `pollInterval`.
