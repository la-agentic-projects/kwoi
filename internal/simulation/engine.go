// Package simulation implements the shared, event-driven simulation engine that makes stored
// objects behave like a running cluster: node status, scheduling, pod lifecycle, ReplicaSet
// and Deployment controllers, namespace finalization and garbage collection. One work queue
// and a fixed worker pool serve all clusters (docs/adr/0004-simulation-engine.md).
package simulation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/util/workqueue"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/metrics"
	"kwoi.dev/kwoi/internal/registry"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// Config holds simulation behavior settings.
type Config struct {
	Seed               int64
	Workers            int
	SchedulingDelay    time.Duration
	PodStartupDelay    time.Duration
	ReadinessDelay     time.Duration
	TerminationDelay   time.Duration
	PodFailureRate     float64 // probability in [0,1] that a container start fails
	NodeCPU            string
	NodeMemory         string
	NodePods           string
	NodeNamePrefix     string
	ContainerRuntime   string
	DefaultNodeVersion string
	// DefaultTolerationSeconds is added to new pods as not-ready/unreachable NoExecute
	// tolerations (kube-apiserver's DefaultTolerationSeconds admission, default 300).
	DefaultTolerationSeconds int64
	// JobPodDuration is how long a pod owned by a Job runs before it succeeds.
	JobPodDuration time.Duration
	// PersistentVolumes creates a PersistentVolume for every claim the simulation binds.
	PersistentVolumes bool
	// OrphanQuarantine is how long pods of a deleted node wait before the pod GC deletes
	// them (kube-controller-manager: 40 s).
	OrphanQuarantine time.Duration
}

// DefaultConfig returns defaults suitable for interactive use.
func DefaultConfig() Config {
	return Config{Seed: 1, Workers: 8, SchedulingDelay: 100 * time.Millisecond, PodStartupDelay: 500 * time.Millisecond,
		ReadinessDelay: 200 * time.Millisecond, NodeCPU: "8", NodeMemory: "32Gi", NodePods: "110",
		NodeNamePrefix: "kwoi-node", ContainerRuntime: "kwoi://simulated", DefaultTolerationSeconds: 300,
		JobPodDuration: time.Second, OrphanQuarantine: 40 * time.Second, PersistentVolumes: true}
}

type ctrl uint8

const (
	ctrlPod ctrl = iota
	ctrlReplicaSet
	ctrlDeployment
	ctrlNode
	ctrlNodePool
	ctrlNamespace
	ctrlGC            // object deleted: handle dependents of UID
	ctrlOwnerFinal    // terminating owner with orphan/foreground finalizers
	ctrlCRD           // per-cluster CustomResourceDefinition controller
	ctrlNodeLifecycle // pods of a node whose kubelet stopped or came back (task 17)
	ctrlJob           // batch/v1 Job (task 25)
	ctrlDaemonSet     // apps/v1 DaemonSet (task 26)
	ctrlPodGC         // pods bound to a deleted node (PodGC gcOrphaned)
	ctrlStatefulSet   // apps/v1 StatefulSet (task 27)
	ctrlPVC           // simulated volume provisioning (task 27)
	ctrlPV            // PersistentVolume reclaim and protection
	ctrlRule          // declarative lifecycle rules (task 20)
	numCtrls
)

var ctrlNames = [numCtrls]string{"pod", "replicaset", "deployment", "node", "nodepool", "namespace", "gc", "ownerfinalizer", "crd", "nodelifecycle", "job", "daemonset", "podgc", "statefulset", "pvc", "pv", "rule"}

// key identifies a unit of work. Keys are de-duplicated by the queue.
type key struct {
	c    *cluster.Cluster
	kind ctrl
	res  resources.ID // for ctrlGC / ctrlOwnerFinal
	ns   string
	name string
	uid  types.UID
}

// Engine is the shared simulation engine.
type Engine struct {
	cfg   Config
	reg   *registry.Registry
	cat   *resources.Catalog
	queue workqueue.TypedRateLimitingInterface[key]
	log   *slog.Logger

	pods, nodes, namespaces, replicasets, deployments, services, serviceaccounts, configmaps, crds, jobs, daemonsets, revisions *resources.Resource
	statefulsets, pvcs, pvs, storageclasses, leases                                                                             *resources.Resource

	steps stepTracker
	wg    sync.WaitGroup

	seedProfiles map[string]*SeedProfile // set before clusters are created, then read-only

	procOK, procRetry, procErr [numCtrls]interface{ Inc() }
	durations                  [numCtrls]interface{ Observe(float64) }
}

// New creates an engine.
func New(cfg Config, reg *registry.Registry, log *slog.Logger) *Engine {
	if cfg.Workers <= 0 {
		cfg.Workers = 1
	}
	if log == nil {
		log = slog.Default()
	}
	c := reg.Catalog
	e := &Engine{cfg: cfg, reg: reg, cat: c, log: log,
		queue: workqueue.NewTypedRateLimitingQueueWithConfig(
			workqueue.NewTypedItemExponentialFailureRateLimiter[key](50*time.Millisecond, 30*time.Second),
			workqueue.TypedRateLimitingQueueConfig[key]{Name: "kwoi-simulation"}),
		pods: c.MustGVR("", "v1", "pods"), nodes: c.MustGVR("", "v1", "nodes"), namespaces: c.MustGVR("", "v1", "namespaces"),
		replicasets: c.MustGVR("apps", "v1", "replicasets"), deployments: c.MustGVR("apps", "v1", "deployments"),
		services: c.MustGVR("", "v1", "services"), serviceaccounts: c.MustGVR("", "v1", "serviceaccounts"),
		configmaps: c.MustGVR("", "v1", "configmaps"), crds: c.MustGVR("apiextensions.k8s.io", "v1", "customresourcedefinitions"),
		jobs:           c.MustGVR("batch", "v1", "jobs"),
		daemonsets:     c.MustGVR("apps", "v1", "daemonsets"),
		revisions:      c.MustGVR("apps", "v1", "controllerrevisions"),
		statefulsets:   c.MustGVR("apps", "v1", "statefulsets"),
		pvcs:           c.MustGVR("", "v1", "persistentvolumeclaims"),
		pvs:            c.MustGVR("", "v1", "persistentvolumes"),
		storageclasses: c.MustGVR("storage.k8s.io", "v1", "storageclasses"),
		leases:         c.MustGVR("coordination.k8s.io", "v1", "leases"),
		steps:          stepTracker{m: map[*cluster.Cluster]map[key]stepEntry{}},
	}
	for i := ctrl(0); i < numCtrls; i++ {
		e.procOK[i] = metrics.SimEvents.WithLabelValues(ctrlNames[i], "ok")
		e.procRetry[i] = metrics.SimEvents.WithLabelValues(ctrlNames[i], "retry")
		e.procErr[i] = metrics.SimEvents.WithLabelValues(ctrlNames[i], "error")
		e.durations[i] = metrics.SimDuration.WithLabelValues(ctrlNames[i])
	}
	metrics.QueueDepthFunc = e.queue.Len
	return e
}

// ClusterHooks returns hooks to install into the cluster registry.
func (e *Engine) ClusterHooks() cluster.Hooks {
	return cluster.Hooks{
		Created: e.bootstrap,
		ValidateConfig: func(cfg cluster.Config) error {
			if cfg.SeedProfile != "" && e.seedProfiles[cfg.SeedProfile] == nil {
				return fmt.Errorf("unknown seed profile %q (load it with kwoi serve --seed-profile %s=PATH)", cfg.SeedProfile, cfg.SeedProfile)
			}
			return nil
		},
		Updated: func(c *cluster.Cluster, old cluster.Config) {
			e.add(key{c: c, kind: ctrlNodePool})
			e.add(key{c: c, kind: ctrlRule}) // rules may have changed: re-evaluate objects
		},
		Deleted:   func(c *cluster.Cluster) { e.steps.dropCluster(c) },
		StoreHook: e.onEvent,
	}
}

// Start launches the worker pool.
func (e *Engine) Start(ctx context.Context) {
	for i := 0; i < e.cfg.Workers; i++ {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			for e.processNext() {
			}
		}()
	}
	go func() {
		<-ctx.Done()
		e.queue.ShutDown()
	}()
}

// Wait blocks until workers exit after shutdown.
func (e *Engine) Wait() { e.wg.Wait() }

// QueueLen returns the number of ready work items.
func (e *Engine) QueueLen() int { return e.queue.Len() }

func (e *Engine) add(k key)                       { e.queue.Add(k) }
func (e *Engine) addAfter(k key, d time.Duration) { e.queue.AddAfter(k, d) }

// onEvent runs under the cluster store lock: it only enqueues keys.
func (e *Engine) onEvent(cs *memory.ClusterStore, ev *storage.Event) {
	c, ok := cs.Owner.(*cluster.Cluster)
	if !ok {
		return
	}
	o := ev.Object
	switch ev.Resource {
	case e.pods.ID:
		if ev.Type != watch.Deleted {
			e.add(key{c: c, kind: ctrlPod, ns: o.Namespace, name: o.Name})
		}
		if ref := o.ControllerRef(); ref != nil && ref.Kind == "ReplicaSet" {
			e.add(key{c: c, kind: ctrlReplicaSet, ns: o.Namespace, name: ref.Name})
		} else if ref != nil && ref.Kind == "Job" {
			// Same key as Job events: one worker per Job at a time (the queue de-duplicates).
			e.add(key{c: c, kind: ctrlJob, ns: o.Namespace, name: ref.Name})
		} else if ref != nil && ref.Kind == "DaemonSet" {
			e.add(key{c: c, kind: ctrlDaemonSet, ns: o.Namespace, name: ref.Name})
		} else if ref != nil && ref.Kind == "StatefulSet" {
			e.add(key{c: c, kind: ctrlStatefulSet, ns: o.Namespace, name: ref.Name})
		}
	case e.replicasets.ID:
		if ev.Type != watch.Deleted {
			e.add(key{c: c, kind: ctrlReplicaSet, ns: o.Namespace, name: o.Name})
		}
		if ref := o.ControllerRef(); ref != nil && ref.Kind == "Deployment" {
			e.add(key{c: c, kind: ctrlDeployment, ns: o.Namespace, name: ref.Name})
		}
	case e.deployments.ID:
		if ev.Type != watch.Deleted {
			e.add(key{c: c, kind: ctrlDeployment, ns: o.Namespace, name: o.Name})
		}
	case e.nodes.ID:
		if ev.Type == watch.Added {
			e.add(key{c: c, kind: ctrlNode, name: o.Name})
		}
		if ev.Type == watch.Deleted {
			c.SetExternalNode(o.Name, false)
			e.addAfter(key{c: c, kind: ctrlPodGC, name: o.Name}, e.cfg.OrphanQuarantine)
		}
		// Node added, removed, relabelled, tainted or unreachable: re-sync every DaemonSet.
		// onEvent runs under the store lock, so the marker key is resolved by a worker.
		e.add(key{c: c, kind: ctrlDaemonSet})
	case e.daemonsets.ID:
		if ev.Type != watch.Deleted {
			e.add(key{c: c, kind: ctrlDaemonSet, ns: o.Namespace, name: o.Name})
		}
	case e.statefulsets.ID:
		if ev.Type != watch.Deleted {
			e.add(key{c: c, kind: ctrlStatefulSet, ns: o.Namespace, name: o.Name})
		}
	case e.pvcs.ID:
		if ev.Type != watch.Deleted {
			e.add(key{c: c, kind: ctrlPVC, ns: o.Namespace, name: o.Name})
		} else if e.cfg.PersistentVolumes {
			e.add(key{c: c, kind: ctrlPV, name: "pvc-" + string(o.UID)}) // reclaim its volume
		}
	case e.pvs.ID:
		if ev.Type != watch.Deleted && e.cfg.PersistentVolumes {
			e.add(key{c: c, kind: ctrlPV, name: o.Name})
		}
	case e.namespaces.ID:
		if ev.Type != watch.Deleted {
			e.add(key{c: c, kind: ctrlNamespace, name: o.Name})
		}
	case e.crds.ID:
		e.add(key{c: c, kind: ctrlCRD})
	case e.jobs.ID:
		k := key{c: c, kind: ctrlJob, ns: o.Namespace, name: o.Name}
		if ev.Type == watch.Deleted {
			k.uid = o.UID // release the pods' tracking finalizers
		}
		e.add(k)
	}
	if rs := c.Rules(); rs != nil && ev.Type != watch.Deleted {
		if r := c.Resources().Get(ev.Resource); r != nil && len(rs.For(r.GVK.GroupKind())) > 0 {
			e.add(key{c: c, kind: ctrlRule, res: ev.Resource, ns: o.Namespace, name: o.Name})
		}
	}
	switch ev.Type {
	case watch.Deleted:
		e.add(key{c: c, kind: ctrlGC, res: ev.Resource, ns: o.Namespace, name: o.Name, uid: o.UID})
	case watch.Modified:
		if o.Terminating() {
			e.add(key{c: c, kind: ctrlOwnerFinal, res: ev.Resource, ns: o.Namespace, name: o.Name})
		}
	}
}

func (e *Engine) processNext() bool {
	k, quit := e.queue.Get()
	if quit {
		return false
	}
	defer e.queue.Done(k)
	start := time.Now()
	err := e.process(k)
	e.durations[k.kind].Observe(time.Since(start).Seconds())
	switch {
	case err == nil, errors.Is(err, storage.ErrClusterDeleted), apierrors.IsServiceUnavailable(err), apierrors.IsNotFound(err):
		e.procOK[k.kind].Inc()
		e.queue.Forget(k)
	case apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err):
		e.procRetry[k.kind].Inc()
		e.queue.AddRateLimited(k)
	default:
		e.procErr[k.kind].Inc()
		e.log.Debug("simulation error", "controller", ctrlNames[k.kind], "cluster", k.c.Name, "ns", k.ns, "name", k.name, "err", err)
		e.queue.AddRateLimited(k)
	}
	return true
}

func (e *Engine) process(k key) error {
	switch k.kind {
	case ctrlPod:
		return e.syncPod(k)
	case ctrlReplicaSet:
		return e.syncReplicaSet(k)
	case ctrlDeployment:
		return e.syncDeployment(k)
	case ctrlNode:
		return e.syncNode(k)
	case ctrlNodePool:
		return e.syncNodePool(k)
	case ctrlNamespace:
		return e.syncNamespace(k)
	case ctrlGC:
		return e.syncDependents(k)
	case ctrlOwnerFinal:
		return e.syncOwnerFinalizers(k)
	case ctrlCRD:
		return e.syncCRDs(k)
	case ctrlNodeLifecycle:
		return e.syncNodeLifecycle(k)
	case ctrlJob:
		return e.syncJob(k)
	case ctrlDaemonSet:
		return e.syncDaemonSet(k)
	case ctrlPodGC:
		return e.syncOrphanedPods(k)
	case ctrlStatefulSet:
		return e.syncStatefulSet(k)
	case ctrlPVC:
		return e.syncPVC(k)
	case ctrlPV:
		return e.syncPV(k)
	case ctrlRule:
		return e.syncRules(k)
	}
	return nil
}

// stepTracker records when an object entered its current lifecycle step, so configured delays
// are measured with sub-second precision. Entries exist only while a delayed item is queued,
// so memory scales with in-flight transitions, not with stored objects. Entries are grouped
// per cluster so cluster deletion drops them in O(1).
type stepTracker struct {
	mu sync.Mutex
	m  map[*cluster.Cluster]map[key]stepEntry
	n  int
}

type stepEntry struct {
	uid   types.UID
	step  int
	since time.Time
}

// due returns the remaining delay for (k, uid, step), registering the step on first sight.
func (t *stepTracker) due(k key, uid types.UID, step int, delay time.Duration, now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	cm := t.m[k.c]
	if cm == nil {
		cm = map[key]stepEntry{}
		t.m[k.c] = cm
	}
	e, ok := cm[k]
	if !ok || e.uid != uid || e.step != step {
		if !ok {
			t.n++
		}
		e = stepEntry{uid: uid, step: step, since: now}
		cm[k] = e
	}
	return e.since.Add(delay).Sub(now)
}

func (t *stepTracker) forget(k key) {
	t.mu.Lock()
	defer t.mu.Unlock()
	cm := t.m[k.c]
	if _, ok := cm[k]; !ok {
		return
	}
	delete(cm, k)
	t.n--
	if len(cm) == 0 {
		delete(t.m, k.c)
	}
}

func (t *stepTracker) dropCluster(c *cluster.Cluster) {
	t.mu.Lock()
	t.n -= len(t.m[c])
	delete(t.m, c)
	t.mu.Unlock()
}

// Len returns the number of tracked in-flight transitions.
func (t *stepTracker) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n
}

// InFlight returns the number of objects with a pending delayed lifecycle transition.
func (e *Engine) InFlight() int { return e.steps.Len() }
