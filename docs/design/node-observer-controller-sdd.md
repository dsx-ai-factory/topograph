# Software Design Document: Node Observer as a Leader-Elected Controller

## Status

In Progress

## Summary

Run the Node Observer as a controller-runtime controller with leader election, so
exactly one instance acts at a time and `nodeObserver.replicaCount` can be greater
than 1. Behaviour is unchanged: the observer still sends an empty topology request
to the API server when watched resources change.

Addresses [dsx-ai-factory/topograph#751](https://github.com/dsx-ai-factory/topograph/issues/751).
This is the first slice of the controller direction in the cloud native audit
proposal; the API server and node-data-broker are not touched here.

## Problem

- The observer is a Deployment with no leader election. With `replicaCount > 1`, or
  during a rolling update, several instances act at once.
- Planned rail aggregation needs one writer that reacts to changes instead of polling.
- The chart cannot offer availability, because `replicaCount` has to stay at 1.

## Goals

- Exactly one instance acts, including during rolling updates and with `replicaCount > 1`.
- Same watches, same requests, same retry behaviour as today.
- A handover in the middle of a reconcile is safe.

## Non-goals

- Rail aggregation (follow-up).
- Merging the observer and API server, or changing the HTTP API.
- Config schema, label or annotation keys, or `topology.Graph` changes.

## Design

```
            Lease "<release>-node-observer" (release namespace)
                 ▲ acquire / renew                 ▲ standby polls
                 │                                 │
        ┌────────┴─────────┐              ┌────────┴─────────┐
        │ replica A        │              │ replica B        │
        │ LEADER           │              │ STANDBY          │
        │ /healthz  ready  │              │ /healthz  ready  │
        └────────┬─────────┘              └──────────────────┘
                 │ runs only on the leader
                 ▼
   Node · trigger Pod · API-server Pod · broker DaemonSet
                 │  4 filtered caches (label / namespace / field selectors)
                 ▼
   event filters ──► work queue (one key: "cluster-topology")
                 │
                 ▼
        TopologyReconciler ── POST {} ──► Topograph API server
```

### Components

| Part | Role |
|---|---|
| Manager | Owns leader election. Metrics and probe servers off. |
| Controller (unmanaged) | Runs only on the leader. Waits for the API `/healthz`, starts the caches, then the queue. |
| Filtered caches | One per watch, so no cluster-wide Pod cache. Static REST mapper, so no API discovery. |
| Event filters | Same rules as before: node labels, readiness, pod ready transitions, DaemonSet ready or desired change. |
| TopologyReconciler | One key, so bursts coalesce. Generation counters drop obsolete delayed requeues. |
| `/healthz` | Separate server, independent of leadership, so standbys stay Ready. |

### Leader election

- Lease lock in the release namespace. The ID is the release-scoped observer name (`nodeObserver.fullname`), passed as `--leader-election-id`, so two releases in one namespace never share a leader.
- controller-runtime defaults: 15s lease, 10s renew, 2s retry.
- `ReleaseOnCancel`: a rolling update hands over without waiting for expiry.
- On Lease loss the process exits and Kubernetes restarts it. Two writers never overlap.

### Idempotency and handover

- The request body is always `{}`. The API server resolves provider, credentials and engine, and coalesces by request hash.
- A handover mid-reconcile can send one duplicate request. The observer side is safe: only the leader sends, and repeating a request has no side effect there.
- On every leadership acquisition the controller enqueues one initial reconcile, even when all caches are empty. Retry state lives in the old leader's memory, so without it a failed request could be lost if the triggering Pod is already gone.
- Out of scope: ordering of generations inside the API server. `TrailingDelayQueue` runs a handler outside its lock, so a duplicate submitted after the first timer fired runs concurrently with it. This is the same overlap two close events cause today. Serializing generations on the server is a separate change.

### Failure handling

| Case | Behaviour |
|---|---|
| Request fails | Returned as an error. Fixed `retryDelay` through the rate limiter. |
| Broker not ready | `RequeueAfter` 10s. No request sent. |
| New event during retry | Runs immediately. An older delayed entry is postponed or dropped. |
| Delete tombstone without an object | Still triggers a request. |
| API never becomes healthy | `Start` fails after 1 minute and the pod restarts. |

## Implementation

### Manager with leader election (`pkg/node_observer/manager.go`)

```go
func ManagerOptions(leaderElectionID string) ctrl.Options {
	return ctrl.Options{
		LeaderElection:                true,
		LeaderElectionID:              leaderElectionID, // release-scoped, from --leader-election-id
		LeaderElectionResourceLock:    "leases",
		LeaderElectionReleaseOnCancel: true,
		Metrics:                       metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress:        "0",
	}
}
```

### Run the controller only on the leader

A runnable that implements `NeedLeaderElection() == true` is started by the manager only after the Lease is acquired, and its context is cancelled when the Lease is lost.

```go
mgr, _ := node_observer.NewManager(konfig)
mgr.Add(controller.AsLeaderRunnable())        // leader only
g.Add(func() error { return mgr.Start(ctx) }, func(error) { cancel() })
// healthz.Serve stays a separate actor, so standbys remain Ready
```

### One filtered cache per watch (`pkg/node_observer/controller.go`)

```go
cache.New(restCfg, cache.Options{
	Mapper: staticRESTMapper(),               // Node, Pod, DaemonSet: no discovery calls
	ByObject: map[client.Object]cache.ByObject{
		&corev1.Pod{}: {Label: selector, Namespaces: namespaces(ns)},
	},
})
```

### Events map to one key; the reconciler decides

```go
func (s *TopologyReconciler) request() reconcile.Request {
	s.requestedGeneration.Add(1)              // bump on every relevant event
	return topologyRequest                    // always the same key
}

func (s *TopologyReconciler) Reconcile(ctx context.Context, _ reconcile.Request) (reconcile.Result, error) {
	gen := s.requestedGeneration.Load()
	if gen <= s.completedGeneration { return reconcile.Result{}, nil }          // obsolete
	if gen == s.attemptedGeneration && time.Now().Before(s.retryNotBefore) {
		return reconcile.Result{RequeueAfter: time.Until(s.retryNotBefore)}, nil // too early
	}
	// ... send POST {}; error -> rate-limited retry, broker not ready -> RequeueAfter
}
```

### Initial reconcile on every leadership acquisition

```go
// Started only on the leader, so it runs once per acquisition.
ctl.Watch(source.Func(func(_ context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) error {
	q.Add(r.request()) // bumps requestedGeneration, so Reconcile does not skip it
	return nil
}))
```

### Fixed retry cadence

```go
controller.NewUnmanaged("node-observer", controller.Options{
	Reconciler:  r,
	RateLimiter: workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](retryDelay, retryDelay),
	UsePriorityQueue: ptr(false),
})
```

### What is removed

- `status_informer.go`: the five informer factories, the hand-rolled queue and the worker loop.
- The `oklog/run` signal handler, replaced by `ctrl.SetupSignalHandler`.

## Chart changes

- Namespaced `Role` and `RoleBinding` for `coordination.k8s.io/leases` (`get`, `create`, `update`):

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: {{ include "nodeObserver.rbacName" . }}-leader-election
  namespace: {{ .Release.Namespace }}
rules:
- apiGroups: [coordination.k8s.io]
  resources: [leases]
  verbs: [get,create,update]
```

- `deployment.yaml` passes the release-scoped Lease ID:

```yaml
args:
  - -v={{ .Values.verbosity }}
  - --leader-election-id={{ include "nodeObserver.fullname" . }}
```

- New `charts/topograph/templates/nodeObserver/pdb.yaml`, rendered only when more than one replica runs:

```yaml
{{- if gt (int .Values.nodeObserver.replicaCount) 1 }}
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: {{ include "nodeObserver.fullname" . }}
  namespace: {{ .Release.Namespace }}
spec:
  minAvailable: 1
  selector:
    matchLabels:
      {{- include "nodeObserver.selectorLabels" . | nindent 6 }}
{{- end }}
```

- `values.schema.json`: allow `nodeObserver.replicaCount: 0`, which pauses the observer. It currently requires at least 1, and the strict single-writer upgrade below needs 0.

```json
"replicaCount": { "type": "integer", "minimum": 0 }
```

- `values.yaml` and `NOTES.txt`: `replicaCount > 1` is supported and only the leader acts, and 0 pauses the observer. The default stays 1.
- No other new values. The Lease namespace comes from the pod's service account.

## Testing

- Unit: reconciler generations and retries, event filters, tombstones, stop on cancel.
- Controller: fake informers drive end-to-end runs (retry until success, cancellation).
- Acquisition: the first reconcile runs on a new leader whose caches are empty.
- Release scoping: two releases in one namespace use different Lease IDs.
- Handover: two instances on one Lease, leader stops, standby takes over. Needs envtest or a kind cluster.
- Chart: helm-unittest suites and render snapshots, including `replicaCount: 0` passing schema validation and rendering no PodDisruptionBudget.

## Rollout

- `replicaCount` defaults to 1, so a default install behaves as before, plus the Lease.
- Operators opt into `replicaCount > 1`. The PodDisruptionBudget keeps one pod available during voluntary disruptions such as node drains.
- First upgrade: the Deployment uses the default `RollingUpdate`, and the old image ignores the Lease. The old and new pod can both send requests until the old one stops. This is today's behaviour on every rollout, and the request is idempotent. For a strict single writer, upgrade once with `nodeObserver.replicaCount: 0` (allowed by the schema change above), then set it back to 1.
- Rollback: first set `nodeObserver.replicaCount` to 1 and wait for the extra pods to stop, then restore the previous image. The previous image ignores the Lease, so it would run the observer on every replica. The extra RBAC is harmless.

## Decisions

- The default `replicaCount` stays 1. Revisit it after a real-cluster handover test exists.
- A `PodDisruptionBudget` is added when `replicaCount > 1`.

## Open questions

- Where does the `NodeNICTopology` cleanup live? It is not in this repository, and the issue lists it as work to move into a reconciler.
