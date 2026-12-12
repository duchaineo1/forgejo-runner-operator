# Design

Status: implemented, and tested against Forgejo 15.0.12 with runner 13.3.0. Open questions are at the end.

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

1. List active jobs at the scope, filtered by the set's label names. Forgejo
   returns only jobs whose every `runs_on` label is in the list, and the
   controller checks again. "Active" means waiting *or* running: a running
   job stays in the list with its `task_id`.
2. Desired = one EphemeralRunner per `waiting` job handle that does not
   already have one, plus enough idle (handle-less) runners to reach
   `minRunners`. The total is capped at `maxRunners`, oldest jobs first.
3. Create the missing EphemeralRunners. Delete finished ones (Failed ones
   after an hour, so they can be inspected) and idle runners with a stale
   `templateHash`.
4. A bound runner whose job is no longer waiting, and which hasn't reported
   running it, may have lost it (cancelled, or taken by another runner).
   Forgejo hands a job over before the runner's status catches up: in
   testing, jobs showed `running` while their runners still said
   `Registered`. So after a 30-second grace, the controller asks Forgejo for
   the runner's status and deletes it only if it isn't `active`.
5. Write counts and a `Ready` condition to status. A 403 from Forgejo comes
   with a hint about scope ownership.

Runner names are deterministic: `{set}-{hash of the job handle}` for bound
runners, `{set}-idle-{n}` for idle ones. A reconcile working from a stale
cache can then not create a second runner for the same job: the create fails
with AlreadyExists. That is also why set names are limited to 46 characters
(runner names are used as label values, at most 63).

Status is written with a merge patch. The controller is its only writer, and
EphemeralRunner events requeue the set often, so updates with optimistic
locking mostly produced conflicts.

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
   runners (Failed ones after an hour). A finalizer `DELETE`s the Forgejo registration in case the runner
   never ran a job (Forgejo only removes ephemeral runners that did).

### Orphan sweep

Every runner the operator registers carries a description marker
(`managed-by=forgejo-runner-operator/{namespace}/{scaleset}`). On a slower
interval (10 minutes), the scale set controller lists `visible=false`
runners at its scope and deletes those carrying its marker whose name
matches no EphemeralRunner. This covers runners leaked by crashes between
register and status write. A runner is named after its EphemeralRunner, which
exists before the runner is registered, so a registration in progress is never
swept.

### Cache

With `spec.cache`, the scale set controller runs forgejo-runner's own
`cache-server` (a Deployment of one, since the server keeps its index in an
embedded database), on a PVC, behind a Service and a NetworkPolicy that admits
only the set's runner pods. It generates a secret once and stores it in a
Secret.

Runners keep running their cache proxy, which job containers talk to. Pointed
at the server with `cache.external_server`, the proxy signs every request with
the repository of the job (an HMAC keyed by the shared secret), and the server
scopes entries by repository. Pull request runs write under their own
isolation key. The EphemeralRunner controller writes the server's URL into the
runner's config, and the secret into the runner's credentials Secret, read
through `secret_url: file:`. Job containers never see it.

The runner reference (`spec.cache` on the EphemeralRunner) is part of the
template hash only when set, so turning the cache on replaces idle runners,
and sets without a cache keep their hash. Objects are rewritten only when the
hash of their desired spec changes, so polling doesn't produce writes.

Tested in a cluster: a second run in a new pod restored the first run's entry,
a request with a forged signature was refused, and a pod outside the set could
not connect.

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
  then loses its job, and the scale set deletes it (step 4 above), so it
  self-heals at the cost of a wasted pod. An alternative: warm pods
  that start dind and wait for the operator to hand them a handle (through a
  file or annotation), then exec one-job.
- **Token scope.** Forgejo checks ownership, not collaborator rights: a
  repository admin who doesn't own the repository gets `403 user should be
  the owner of the repo`. Still to confirm: the minimal permission per scope
  (`write:admin`, `write:organization`, `write:repository`, `write:user`),
  and whether a site administrator's token works at every scope.
- **Many scale sets on one instance.** Each set polls separately. If that
  gets chatty, share one poll per (url, scope, token) and fan out.
- **Image caches.** `actions/cache` is covered (see Cache above), but per-pod
  DinD still pulls every job image from scratch. Options: a pull-through
  registry cache for job images (dind `--registry-mirror` covers Docker Hub
  only), and a registry-backed BuildKit cache for builds. A shared PVC for
  `/var/lib/docker` isn't safe for concurrent writers.
