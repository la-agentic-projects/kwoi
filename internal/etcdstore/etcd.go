//go:build etcd

package etcdstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/zap"
	"k8s.io/client-go/kubernetes/scheme"

	"kwoi.dev/kwoi/internal/cluster"
	"kwoi.dev/kwoi/internal/metrics"
	"kwoi.dev/kwoi/internal/resources"
	"kwoi.dev/kwoi/internal/storage/memory"
)

// Available reports whether this binary was built with the etcd profile.
const Available = true

var (
	requestDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "kwoi_etcd_request_duration_seconds",
		Help:    "Latency of etcd requests of the etcd storage profile by operation.",
		Buckets: []float64{0.0005, 0.001, 0.002, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5},
	}, []string{"operation"})
	requestErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kwoi_etcd_request_errors_total", Help: "Failed etcd requests by operation."}, []string{"operation"})
	watchEvents = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "kwoi_etcd_watch_events_total", Help: "Events received by the prefix watch (--etcd-watch)."})
	compactedRevision = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "kwoi_etcd_compacted_revision", Help: "Revision of the last compaction."})
	registerOnce sync.Once
)

// Backend is a connection to the shared etcd.
type Backend struct {
	cli    *clientv3.Client
	cfg    Config
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// Open connects to etcd and prepares the key prefix.
func Open(cfg Config) (*Backend, error) {
	if cfg.Prefix == "" {
		cfg.Prefix = "/kwoi"
	}
	cfg.Prefix = "/" + strings.Trim(cfg.Prefix, "/")
	if cfg.Prefix == "/" || cfg.Prefix == "/registry" {
		return nil, fmt.Errorf("refusing etcd prefix %q: it is a real cluster's key space", cfg.Prefix)
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = 10 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	registerOnce.Do(func() {
		metrics.Registry.MustRegister(requestDuration, requestErrors, watchEvents, compactedRevision)
	})
	cli, err := clientv3.New(clientv3.Config{Endpoints: cfg.Endpoints, DialTimeout: 5 * time.Second, Logger: zap.NewNop()})
	if err != nil {
		return nil, err
	}
	b := &Backend{cli: cli, cfg: cfg}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.RequestTimeout)
	defer cancel()
	cr, err := cli.Get(ctx, cfg.Prefix+"/", clientv3.WithPrefix(), clientv3.WithCountOnly())
	if err != nil {
		cli.Close()
		return nil, fmt.Errorf("etcd %v: %w", cfg.Endpoints, err)
	}
	if cr.Count > 0 {
		if !cfg.Reset {
			cli.Close()
			return nil, fmt.Errorf("etcd prefix %s holds %d keys of an earlier run (KWOI does not restore state); start with --etcd-reset to delete them", cfg.Prefix, cr.Count)
		}
		if _, err := cli.Delete(ctx, cfg.Prefix+"/", clientv3.WithPrefix()); err != nil {
			cli.Close()
			return nil, err
		}
		cfg.Log.Info("etcd prefix reset", "prefix", cfg.Prefix, "deletedKeys", cr.Count)
	}
	bg, stop := context.WithCancel(context.Background())
	b.cancel = stop
	if cfg.CompactionInterval > 0 {
		b.wg.Add(1)
		go b.compactor(bg)
	}
	if cfg.Watch {
		b.wg.Add(1)
		go b.watcher(bg, cr.Header.Revision+1)
	}
	return b, nil
}

// Close stops background work and closes the client.
func (b *Backend) Close() error {
	b.cancel()
	b.wg.Wait()
	return b.cli.Close()
}

// ForCluster returns the persister of one cluster. It is used only under that cluster's store
// lock, so it needs no locking of its own.
func (b *Backend) ForCluster(c *cluster.Cluster) memory.Persister {
	return &persister{b: b, c: c, prefixes: map[resources.ID]string{}}
}

// compactor mirrors kube-apiserver's compactor: each tick compacts to the revision observed
// at the previous tick, so at least one interval of history stays available to watchers.
func (b *Backend) compactor(ctx context.Context) {
	defer b.wg.Done()
	t := time.NewTicker(b.cfg.CompactionInterval)
	defer t.Stop()
	var last int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		rctx, cancel := context.WithTimeout(ctx, b.cfg.RequestTimeout)
		cur, err := b.cli.Get(rctx, b.cfg.Prefix+"/compact-probe", clientv3.WithCountOnly())
		if err == nil && last > 0 {
			start := time.Now()
			_, err = b.cli.Compact(rctx, last)
			b.observe("compact", start, err)
			if err == nil {
				compactedRevision.Set(float64(last))
			}
		}
		cancel()
		if err != nil && ctx.Err() == nil {
			b.cfg.Log.Warn("etcd compaction failed", "err", err)
		}
		if cur != nil {
			last = cur.Header.Revision
		}
	}
}

// watcher consumes etcd watch events of all keys, like an apiserver's watch cache does.
func (b *Backend) watcher(ctx context.Context, rev int64) {
	defer b.wg.Done()
	for ctx.Err() == nil {
		wc := b.cli.Watch(clientv3.WithRequireLeader(ctx), b.cfg.Prefix+"/", clientv3.WithPrefix(), clientv3.WithRev(rev))
		for resp := range wc {
			if err := resp.Err(); err != nil {
				if resp.CompactRevision > 0 {
					rev = resp.CompactRevision
				}
				break
			}
			watchEvents.Add(float64(len(resp.Events)))
			rev = resp.Header.Revision + 1
		}
	}
}

func (b *Backend) observe(op string, start time.Time, err error) {
	requestDuration.WithLabelValues(op).Observe(time.Since(start).Seconds())
	if err != nil {
		requestErrors.WithLabelValues(op).Inc()
	}
}

type persister struct {
	b *Backend
	c *cluster.Cluster
	// prefixes of the resources written so far, for DeleteResource after a custom resource
	// definition is gone and for DeleteCluster.
	prefixes map[resources.ID]string
}

// resourcePrefix returns "<prefix>/<resource prefix>/<cluster>" for res.
func (p *persister) resourcePrefix(res resources.ID) (string, error) {
	r := p.c.Resources().Get(res)
	if r == nil {
		if s, ok := p.prefixes[res]; ok {
			return s, nil
		}
		return "", fmt.Errorf("unknown resource %d", res)
	}
	s := p.b.cfg.Prefix + "/" + StoragePrefix(r) + "/" + p.c.Name
	p.prefixes[res] = s
	return s, nil
}

func (p *persister) key(res resources.ID, ns, name string) (string, error) {
	pre, err := p.resourcePrefix(res)
	if err != nil {
		return "", err
	}
	if ns == "" {
		return pre + "/" + name, nil
	}
	return pre + "/" + ns + "/" + name, nil
}

func (p *persister) txn(op, key string, cmp clientv3.Cmp, then clientv3.Op) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), p.b.cfg.RequestTimeout)
	defer cancel()
	start := time.Now()
	resp, err := p.b.cli.Txn(ctx).If(cmp).Then(then).Else(clientv3.OpGet(key, clientv3.WithKeysOnly())).Commit()
	if err == nil && !resp.Succeeded {
		var got int64
		if rr := resp.Responses; len(rr) > 0 && len(rr[0].GetResponseRange().Kvs) > 0 {
			got = rr[0].GetResponseRange().Kvs[0].ModRevision
		}
		err = fmt.Errorf("etcd %s precondition failed for %s (key mod_revision %d)", op, key, got)
	}
	p.b.observe(op, start, err)
	if err != nil {
		return 0, err
	}
	return resp.Header.Revision, nil
}

func (p *persister) Create(res resources.ID, ns, name string, data []byte) (int64, error) {
	key, err := p.key(res, ns, name)
	if err != nil {
		return 0, err
	}
	return p.txn("create", key, clientv3.Compare(clientv3.ModRevision(key), "=", 0), clientv3.OpPut(key, string(data)))
}

func (p *persister) Update(res resources.ID, ns, name string, data []byte, prevRev int64) (int64, error) {
	key, err := p.key(res, ns, name)
	if err != nil {
		return 0, err
	}
	return p.txn("update", key, clientv3.Compare(clientv3.ModRevision(key), "=", prevRev), clientv3.OpPut(key, string(data)))
}

func (p *persister) Delete(res resources.ID, ns, name string, prevRev int64) (int64, error) {
	key, err := p.key(res, ns, name)
	if err != nil {
		return 0, err
	}
	return p.txn("delete", key, clientv3.Compare(clientv3.ModRevision(key), "=", prevRev), clientv3.OpDelete(key))
}

func (p *persister) deleteRanges(prefixes []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), p.b.cfg.RequestTimeout)
	defer cancel()
	var errs []error
	for len(prefixes) > 0 {
		n := min(len(prefixes), 100) // etcd --max-txn-ops defaults to 128
		ops := make([]clientv3.Op, n)
		for i, pre := range prefixes[:n] {
			ops[i] = clientv3.OpDelete(pre+"/", clientv3.WithPrefix())
		}
		start := time.Now()
		_, err := p.b.cli.Txn(ctx).Then(ops...).Commit()
		p.b.observe("delete_range", start, err)
		if err != nil {
			// The objects are gone from memory either way; the keys stay in etcd.
			p.b.cfg.Log.Warn("etcd range delete failed, keys left behind", "prefixes", prefixes[:n], "err", err)
		}
		errs = append(errs, err)
		prefixes = prefixes[n:]
	}
	return errors.Join(errs...)
}

func (p *persister) DeleteResource(res resources.ID) error {
	pre, err := p.resourcePrefix(res)
	if err != nil {
		return nil // nothing was written for it
	}
	return p.deleteRanges([]string{pre})
}

func (p *persister) DeleteCluster() error {
	seen := map[string]bool{}
	var pres []string
	for _, pre := range p.prefixes {
		if !seen[pre] {
			seen[pre] = true
			pres = append(pres, pre)
		}
	}
	if len(pres) == 0 {
		return nil
	}
	return p.deleteRanges(pres)
}

// storagePrefixes are kube-apiserver's etcd key prefixes that differ from the resource name
// (pkg/registry/*/storage); other built-in resources use their resource name.
var storagePrefixes = map[string]string{
	"services": "services/specs", "endpoints": "services/endpoints", "nodes": "minions",
	"ingresses": "ingress",
}

// StoragePrefix is the key segment kube-apiserver uses for a resource: the resource name for
// built-in types (with a few historical exceptions), "<group>/<resource>" for custom
// resources and CustomResourceDefinitions.
func StoragePrefix(r *resources.Resource) string {
	if !scheme.Scheme.Recognizes(r.GVK) {
		return r.GVR.Group + "/" + r.GVR.Resource
	}
	if p, ok := storagePrefixes[r.GVR.Resource]; ok && r.GVR.Group == "" || ok && r.GVR.Resource == "ingresses" {
		return p
	}
	return r.GVR.Resource
}
