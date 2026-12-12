# Examples

See the [`examples/`](https://github.com/duchaineo1/forgejo-runner-operator/tree/main/examples) directory for ready-to-use manifests:

- [`basic.yaml`](https://github.com/duchaineo1/forgejo-runner-operator/blob/main/examples/basic.yaml): runners for one repository, jobs in Docker containers
- [`organization.yaml`](https://github.com/duchaineo1/forgejo-runner-operator/blob/main/examples/organization.yaml): runners for a whole organization, with one warm runner
- [`host-mode.yaml`](https://github.com/duchaineo1/forgejo-runner-operator/blob/main/examples/host-mode.yaml): no Docker and no privileged containers
- [`full.yaml`](https://github.com/duchaineo1/forgejo-runner-operator/blob/main/examples/full.yaml): every option, including a private CA, MTU, runner config and scheduling
- [`workflow.yaml`](https://github.com/duchaineo1/forgejo-runner-operator/blob/main/examples/workflow.yaml): a workflow that runs on `basic.yaml`

Apply an example:

```bash
kubectl apply -f examples/basic.yaml
```
