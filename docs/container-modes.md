# Container modes

forgejo-runner runs each job step in a container through a Docker API, or directly on its own host. `containerMode` picks which of these a runner pod supports.

| | `DinD` (default) | `Host` |
|---|---|---|
| Label form | `name:docker://image` | `name:host` |
| Steps run in | a container per job, in a dind sidecar | the runner container itself |
| `services:` and `container:` in workflows | yes | no |
| Privileged pod | yes (the dind sidecar) | no |
| Tools available to steps | anything in the label's image | only what the runner image has |

## DinD

The pod gets a `docker:dind` sidecar. Job containers run inside it, so workflows behave as they do on a regular forgejo-runner host.

How the sidecar is set up:

- **Native sidecar.** It starts before the runner, which waits for the Docker socket to exist, and it is stopped when the runner exits, so the pod completes with the job.
- **Unix socket only.** dockerd listens on a socket in a shared `emptyDir`. The image's default TCP listener (port 2375, unauthenticated when TLS is off) is never started.
- **Non-root runner.** The socket is group-owned by the runner's uid (1000), so the runner container runs as non-root without privilege escalation. Only the dind sidecar is privileged.
- **Fresh state per job.** `/var/lib/docker` is an `emptyDir`, so images are pulled again for every job. A registry pull-through cache helps.

### MTU

dockerd's bridges default to an MTU of 1500. On pod networks with a lower MTU (VXLAN overlays usually use 1450), packets from job containers get dropped and large downloads stall. Set `dind.mtu` to your pod network's MTU:

```yaml
spec:
  dind:
    mtu: 1450
```

This sets both the default bridge and the per-job networks forgejo-runner creates.

## Host

```yaml
spec:
  containerMode: Host
  runnerImage: registry.example.com/ci/runner-with-tools:1.0
  labels:
    - "native:host"
```

Steps run directly in the runner container, with no Docker. The pod needs no privileges, but steps can only use the tools in the runner image. Build your own image `FROM code.forgejo.org/forgejo/runner` with what your jobs need (git, node for JavaScript actions, compilers, and so on).

Because every job gets a fresh pod, host mode does not share state between jobs either.

## Not supported (yet)

- **One pod per job container** (ARC's "kubernetes mode"). forgejo-runner has no hook for this. Upstream is discussing a backend plug-in interface.
- **Rootless dind.** Planned.
