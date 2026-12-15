# Metrics

The operator serves Prometheus metrics on its metrics endpoint (`:8443`, HTTPS, `/metrics`), next to the standard controller-runtime and Go runtime metrics. All of its own metrics start with `forgejo_runner_operator_`.

## Scraping

The Helm chart creates the metrics Service by default (`metrics.enable: true`). To have the Prometheus Operator scrape it, turn on the ServiceMonitor:

```yaml
prometheus:
  enable: true
```

The endpoint checks who is asking: Prometheus's service account needs the `forgejo-runner-operator-metrics-reader` ClusterRole that the chart creates.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: prometheus-forgejo-runner-operator-metrics
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: forgejo-runner-operator-metrics-reader
subjects:
  - kind: ServiceAccount
    name: prometheus-k8s        # your Prometheus's service account
    namespace: monitoring
```

Without cert-manager (`certmanager.enable: false`) the endpoint uses a self-signed certificate, and the ServiceMonitor skips verifying it. If you turn on `networkPolicy.enable`, only namespaces labelled `metrics: enabled` can reach the endpoint.

## Grafana dashboard

[`dashboards/forgejo-runner-operator.json`](https://github.com/duchaineo1/forgejo-runner-operator/blob/main/dashboards/forgejo-runner-operator.json) shows the metrics below: scale set sizes against `maxRunners`, job queue and runner startup times, runner outcomes, Forgejo API health, and the controllers' reconcile errors and work queues. Import it in Grafana (*Dashboards → New → Import*) and pick your Prometheus data source. With the Grafana Operator:

```yaml
apiVersion: grafana.integreatly.org/v1beta1
kind: GrafanaDashboard
metadata:
  name: forgejo-runner-operator
spec:
  instanceSelector:
    matchLabels:
      dashboards: grafana
  url: https://raw.githubusercontent.com/duchaineo1/forgejo-runner-operator/main/dashboards/forgejo-runner-operator.json
  datasources:
    - inputName: DS_PROMETHEUS
      datasourceName: Prometheus
```

CI jobs come in bursts, so latency quantiles are computed over a window you pick at the top (`1h` by default). A short window leaves gaps between jobs.

## Scale sets

Labelled by `namespace` and `scaleset`. These series are removed when the scale set is deleted.

| Metric | Type | Meaning |
|---|---|---|
| `forgejo_runner_operator_scaleset_waiting_jobs` | gauge | Jobs waiting in Forgejo that the set can serve. |
| `forgejo_runner_operator_scaleset_runners` | gauge | The set's runners, by `state`: `idle` (started, no job yet) or `running`. |
| `forgejo_runner_operator_scaleset_min_runners` | gauge | `spec.minRunners`. |
| `forgejo_runner_operator_scaleset_max_runners` | gauge | `spec.maxRunners`. |
| `forgejo_runner_operator_scaleset_ready` | gauge | `1` when the last poll of Forgejo succeeded, `0` otherwise. |

The gauges match `status` and are updated on every poll.

## Runners and jobs

Also labelled by `namespace` and `scaleset`.

| Metric | Type | Meaning |
|---|---|---|
| `forgejo_runner_operator_runners_completed_total` | counter | EphemeralRunners that finished, by `phase` (`Succeeded`, `Failed`) and `reason` (`JobFinished`, `RunnerFailed`, `PodDeleted`, `InvalidConfig`). |
| `forgejo_runner_operator_runner_startup_seconds` | histogram | For runners created for a job: time from the EphemeralRunner's creation until Forgejo reports the runner busy. Covers registration, pod scheduling, image pulls and the runner fetching its job. |
| `forgejo_runner_operator_job_queue_seconds` | histogram | Time from the scale set first seeing a job waiting until the runner created for it starts it. It is higher than startup time when `maxRunners` holds the job back. |

Both histograms are only as fine as the polling: a runner created for a job is checked every 2 seconds until it is seen busy (for up to 2 minutes, then every 15 seconds), and a job is first seen within one `pollInterval`, which the queue time does not include. Idle runners (from `minRunners`) are not observed, since how long they wait for a job says nothing about the operator. When the operator restarts, it forgets when it first saw the jobs that are still waiting, and their queue time counts from its first poll after the restart.

## Forgejo API

| Metric | Type | Meaning |
|---|---|---|
| `forgejo_runner_operator_forgejo_requests_total` | counter | Forgejo API calls, by `operation` (`list_jobs`, `register_runner`, `get_runner`, `list_runners`, `delete_runner`) and `code` (the HTTP status, or `error` when no answer came). |
| `forgejo_runner_operator_forgejo_request_duration_seconds` | histogram | API call latency, by `operation`. |

## Example alerts

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
metadata:
  name: forgejo-runner-operator
spec:
  groups:
    - name: forgejo-runner-operator
      rules:
        - alert: ForgejoRunnerScaleSetNotReady
          expr: forgejo_runner_operator_scaleset_ready == 0
          for: 10m
          annotations:
            summary: "Scale set {{ $labels.namespace }}/{{ $labels.scaleset }} can't reach Forgejo"
        - alert: ForgejoRunnerJobsStuck
          # Jobs have been waiting the whole time, with no runner busy.
          expr: |
            min_over_time(forgejo_runner_operator_scaleset_waiting_jobs[15m]) > 0
            and on (namespace, scaleset)
            max_over_time(forgejo_runner_operator_scaleset_runners{state="running"}[15m]) == 0
          annotations:
            summary: "Jobs for {{ $labels.namespace }}/{{ $labels.scaleset }} have waited 15m with no runner busy"
        - alert: ForgejoRunnerScaleSetAtMax
          expr: |
            sum by (namespace, scaleset) (forgejo_runner_operator_scaleset_runners)
              >= on (namespace, scaleset) forgejo_runner_operator_scaleset_max_runners
            and on (namespace, scaleset) forgejo_runner_operator_scaleset_waiting_jobs > 0
          for: 30m
          annotations:
            summary: "{{ $labels.namespace }}/{{ $labels.scaleset }} has been at maxRunners with jobs waiting for 30m"
        - alert: ForgejoRunnersFailing
          expr: |
            sum by (namespace, scaleset) (increase(forgejo_runner_operator_runners_completed_total{phase="Failed"}[1h])) > 3
          annotations:
            summary: "Runners of {{ $labels.namespace }}/{{ $labels.scaleset }} are failing"
```

Some useful queries:

```promql
# 90th percentile time from a job queueing to it starting, per scale set
histogram_quantile(0.9, sum by (namespace, scaleset, le) (rate(forgejo_runner_operator_job_queue_seconds_bucket[1h])))

# Forgejo API error ratio. 404s are left out: Forgejo deletes ephemeral
# runners after their job, so get_runner and delete_runner often get one.
sum(rate(forgejo_runner_operator_forgejo_requests_total{code=~"error|401|403|5.."}[5m]))
  / sum(rate(forgejo_runner_operator_forgejo_requests_total[5m]))
```
