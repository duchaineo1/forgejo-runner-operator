# forgejo-runner-operator

A Kubernetes operator that runs [Forgejo Actions](https://forgejo.org/docs/latest/user/actions/) jobs in ephemeral pods: one fresh pod per job, started when the job is queued and gone when it ends.

It is inspired by GitHub's [actions-runner-controller](https://github.com/actions/actions-runner-controller) (ARC), adapted to what Forgejo offers. Forgejo has no job message queue, but it lets you register runners through its API and bind a runner to one job, so the operator polls the queue and starts a runner per job.

!!! warning "Early development"
    Both controllers work and have been tested against Forgejo 15, but the API is `v1alpha1` and may still change. Releases (image and Helm chart) are published to `ghcr.io/duchaineo1`.

| Resource | What it manages |
|---|---|
| [`RunnerScaleSet`](runnerscaleset.md) | A pool of runners for a set of labels, sized to the waiting jobs, from `minRunners` to `maxRunners` |
| [`EphemeralRunner`](ephemeralrunner.md) | One ephemeral runner registration and the pod that runs its single job. Created by the scale set. |

## Why ephemeral runners

- **A clean environment per job.** Nothing leaks from one job to the next: no Docker cache, no stray files, no leftover processes. What should carry over goes through `actions/cache`, which a scale set can back with a [shared cache server](runnerscaleset.md#cache).
- **Short-lived credentials.** Each runner gets its own token, which Forgejo revokes after the job. A leaked token can at most fetch the job it was made for.
- **No idle capacity.** Runners exist while there is work (or as many as you keep warm with `minRunners`).

## Requirements

- Forgejo **15.0** or newer (ephemeral registration and the `runners/jobs` API)
- forgejo-runner **12.8** or newer (`one-job --handle`); the default image is 13.3.0
- Kubernetes **1.29** or newer (native sidecars, used for the dind container)

## Where to go next

- **[Getting started](getting-started.md)**: install the operator, create a token and run your first job.
- **[Container modes](container-modes.md)**: Docker-in-Docker or host mode, and what each costs in privileges.
- **[Design](design.md)**: how the operator is built and why.
