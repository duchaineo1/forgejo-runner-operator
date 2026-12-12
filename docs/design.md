# Design

Status: the EphemeralRunner part is implemented and was tested against Forgejo 15.0.12 with runner 13.3.0. The RunnerScaleSet part is still being built. Open questions are at the end.

## Goal

Run Forgejo Actions jobs on Kubernetes the way
[ARC](https://github.com/actions/actions-runner-controller) runs GitHub
Actions jobs: one fresh pod per job, scaled from the job queue (to zero when
idle), with no long-lived runner credentials sitting in the cluster.

## What Forgejo gives us (>= 15.0, runner >= 12.8)

| Need | Forgejo |
|---|---|
| Know what work is queued | `GET {scope}/actions/runners/jobs?labels=a,b`: active jobs with `handle`, `runs_on`, `status` |
| Get runner credentials without the CLI | `POST {scope}/actions/runners` `{"name","ephemeral":true}` → `{id, uuid, token}` |
| A runner that does one job and leaves | `forgejo-runner one-job` (`daemon` refuses ephemeral registrations) |
| Bind a runner to one job | `one-job --handle <handle> --wait`: Forgejo gives that job attempt or nothing |
| Clean up | `DELETE {scope}/actions/runners/{id}` (soft delete); ephemeral runners are deleted by Forgejo after their job |

`{scope}` is `/admin`, `/orgs/{org}`, `/user` or `/repos/{owner}/{repo}`.

How this differs from GitHub, and what it changes in the design:

- **No message queue or long-poll session.** ARC runs a listener pod per scale
  set because GitHub hands out jobs through a session-based message queue.
  Forgejo only has a list endpoint, so the controller polls it itself and
  there is no listener pod. One fewer moving part and one fewer place holding
  the token.
- **Jobs can be bound to runners.** GitHub picks which runner gets a job.
  With `--handle`, we decide: each EphemeralRunner is created *for* a
  specific job attempt. That avoids the label-superset race (a `[docker, gpu]`
  runner stealing a `[docker]` job and leaving the gpu job stranded).
- **"waiting" does not mean runnable.** A job held back by a concurrency
  group still shows as `waiting`. Its runner therefore uses `--wait` and sits
  idle until Forgejo releases the job. Those runners are counted against
  `maxRunners`.
- **No Kubernetes-native job executor.** forgejo-runner runs job containers
  through a Docker API. It has no equivalent of ARC's container hooks (one
  pod per job container). Upstream is discussing a backend plug-in
  interface. Until that lands, it's DinD or host mode.

## Resources

```
RunnerScaleSet  (user-facing)                          ─┐
  forgejo url / scope / token secret, labels,           │ polls {scope}/actions/runners/jobs
  min/max runners, containerMode, pod template          │ every pollInterval
        │ owns                                         ─┘
        ▼
EphemeralRunner (one per job, operator-managed)        ── POST {scope}/actions/runners (ephemeral)
  jobHandle, templateHash                                 → Secret {uuid, token}
        │ owns                                            → Pod
        ▼
Pod: runner (forgejo-runner one-job --handle H --wait)
     + dind native sidecar (DinD mode)
```

There is deliberately no middle layer like ARC's EphemeralRunnerSet. There,
it exists to roll template changes out across long-lived runners. Here every
runner lives for one job, so a `templateHash` on each EphemeralRunner is
enough: busy runners finish on the old template, and idle ones with a stale
hash are replaced.

### RunnerScaleSet controller

Each `pollInterval`:

1. List active jobs at the scope, filtered by the set's label names (Forgejo
   returns only jobs whose every `runs_on` label is in the list).
2. Desired = one EphemeralRunner per `waiting` job handle that does not
   already have one, plus enough idle (handle-less) runners to reach
   `minRunners`. The total is capped at `maxRunners`, oldest jobs first.
3. Create the missing EphemeralRunners. Delete runners whose handle is no
   longer active and which never got their job (cancelled, or taken by
   someone else). Delete idle runners with a stale `templateHash`.
4. Write counts and a `Ready` condition (token works, scope reachable) to
   status.

### EphemeralRunner controller

1. Register an ephemeral runner (named after the EphemeralRunner), store `uuid` and
   `token` in a Secret owned by the EphemeralRunner, and record `runnerId`.
2. Create the pod: the user's template merged with the operator's `runner`
   container (`one-job --handle --wait`, labels, token from the Secret) and,
   in DinD mode, a privileged `docker:dind` native sidecar.
   `restartPolicy: Never`. Since the sidecar is native, it stops when the
   runner exits, so the pod completes without `shareProcessNamespace` hacks.
3. Track the phase from the pod and from Forgejo's runner status
   (`idle` → Registered, `active` → Running).
4. When the pod finishes: Succeeded or Failed. The scale set deletes finished
   runners. A finalizer `DELETE`s the Forgejo registration in case the runner
   never ran a job (Forgejo only removes ephemeral runners that did).

### Orphan sweep

Every runner the operator registers carries a description marker
(`managed-by=forgejo-runner-operator/{namespace}/{scaleset}`). On a slower
interval, the scale set controller lists `visible=false` runners at its
scope and deletes those carrying its marker that no EphemeralRunner knows
about. This covers runners leaked by crashes between register and status
write.

## Container modes

- **DinD** (default): privileged `docker:dind` native sidecar. The runner
  talks to it over a shared unix socket, and the TCP listener is disabled.
  The socket is group-owned by uid 1000, so the runner itself is non-root.
  `dind.mtu` sets the bridge MTU, which overlay networks (VXLAN, MTU 1450)
  need, or large downloads stall.
- **Host**: labels use the `host` scheme and steps run in the runner
  container. No privilege. The runner image must carry the job's tooling,
  so users supply their own image.
- Later: rootless DinD, and user-namespaced pods (`hostUsers: false`) to
  take the root out of "privileged".

## Security notes

- Per-job ephemeral credentials. A leaked token can only fetch the job it was
  made for (and with `--handle`, nothing else).
- The Forgejo token (PAT) is read by the controller only. It never goes into
  runner pods.
- Runner pods get `automountServiceAccountToken: false`.
- Planned: a default-deny ingress NetworkPolicy for runner pods. Nothing needs to reach into them.

## Open questions

- **Idle runners vs `--handle`.** Handle-less idle runners (`minRunners > 0`)
  can take a job that a handle-bound runner was created for. The bound runner
  then sees its handle go active-but-not-its-own, and the scale set deletes
  it, so it self-heals at the cost of a wasted pod. An alternative: warm pods
  that start dind and wait for the operator to hand them a handle (through a
  file or annotation), then exec one-job.
- **Token scope.** Forgejo checks ownership, not collaborator rights: a
  repository admin who doesn't own the repository gets `403 user should be
  the owner of the repo`. Still to confirm: the minimal permission per scope
  (`write:admin`, `write:organization`, `write:repository`, `write:user`),
  and whether a site administrator's token works at every scope. The
  controller should turn that 403 into a clear condition message.
- **Many scale sets on one instance.** Each set polls separately. If that
  gets chatty, share one poll per (url, scope, token) and fan out.
- **Caches.** Per-pod DinD means a cold image cache every job. Options:
  a registry pull-through cache, or a shared PVC for `/var/lib/docker` (not
  safe for concurrent writers).
