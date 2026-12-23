package cluster

import (
	"encoding/json"
	"sync"

	"kwoi.dev/kwoi/internal/lifecycle"
)

// Compiled rule sets are shared between clusters with identical rules (usually all clusters
// get the defaults of the Simulation file), so 15,000 clusters parse the templates once.
var ruleCache = struct {
	sync.Mutex
	m map[string]*lifecycle.Set
}{m: map[string]*lifecycle.Set{}}

// ruleCacheMax bounds the cache; beyond it, sets are compiled per cluster.
const ruleCacheMax = 256

func compileRules(rules []lifecycle.Rule) (*lifecycle.Set, error) {
	if len(rules) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(rules)
	if err != nil {
		return nil, err
	}
	k := string(b)
	ruleCache.Lock()
	s, ok := ruleCache.m[k]
	ruleCache.Unlock()
	if ok {
		return s, nil
	}
	s, err = lifecycle.Compile(rules)
	if err != nil {
		return nil, err
	}
	ruleCache.Lock()
	if len(ruleCache.m) < ruleCacheMax {
		ruleCache.m[k] = s
	}
	ruleCache.Unlock()
	return s, nil
}
