package apiserver

import (
	"encoding/json"
	"net/http"
	"strings"

	apidiscoveryv2 "k8s.io/api/apidiscovery/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kwoi.dev/kwoi/internal/resources"
)

const aggregatedV2 = "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList"

// discoveryDocs are pre-encoded discovery documents shared by all clusters.
type discoveryDocs struct {
	groupList  []byte
	groups     map[string][]byte
	resources  map[string][]byte // "group/version" (core: "v1")
	aggCore    []byte
	aggGroups  []byte
	coreLegacy []byte
}

func buildDiscovery(c *resources.Catalog) *discoveryDocs {
	d := &discoveryDocs{groups: map[string][]byte{}, resources: map[string][]byte{}}
	mustJSON := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		return b
	}
	gl := metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"}}
	for _, g := range c.Groups() {
		grp := metav1.APIGroup{TypeMeta: metav1.TypeMeta{Kind: "APIGroup", APIVersion: "v1"}, Name: g}
		for _, gv := range c.GroupVersions(g) {
			grp.Versions = append(grp.Versions, metav1.GroupVersionForDiscovery{GroupVersion: gv.String(), Version: gv.Version})
		}
		grp.PreferredVersion = grp.Versions[0]
		d.groups[g] = mustJSON(grp)
		grp.TypeMeta = metav1.TypeMeta{}
		gl.Groups = append(gl.Groups, grp)
	}
	d.groupList = mustJSON(gl)
	agg := func(groups []string) []byte {
		list := apidiscoveryv2.APIGroupDiscoveryList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupDiscoveryList", APIVersion: "apidiscovery.k8s.io/v2"}}
		for _, g := range groups {
			gd := apidiscoveryv2.APIGroupDiscovery{ObjectMeta: metav1.ObjectMeta{Name: g}}
			for _, gv := range c.GroupVersions(g) {
				l, _ := c.Discovery(gv)
				vd := apidiscoveryv2.APIVersionDiscovery{Version: gv.Version, Freshness: apidiscoveryv2.DiscoveryFreshnessCurrent}
				byName := map[string]*apidiscoveryv2.APIResourceDiscovery{}
				for _, ar := range l.APIResources {
					if strings.Contains(ar.Name, "/") {
						continue
					}
					scope := apidiscoveryv2.ScopeCluster
					if ar.Namespaced {
						scope = apidiscoveryv2.ScopeNamespace
					}
					vd.Resources = append(vd.Resources, apidiscoveryv2.APIResourceDiscovery{
						Resource: ar.Name, ResponseKind: &metav1.GroupVersionKind{Group: gv.Group, Version: gv.Version, Kind: ar.Kind},
						Scope: scope, SingularResource: ar.SingularName, Verbs: ar.Verbs, ShortNames: ar.ShortNames, Categories: ar.Categories,
					})
				}
				for i := range vd.Resources {
					byName[vd.Resources[i].Resource] = &vd.Resources[i]
				}
				for _, ar := range l.APIResources {
					parent, sub, ok := strings.Cut(ar.Name, "/")
					if !ok || byName[parent] == nil {
						continue
					}
					g, v := ar.Group, ar.Version
					if g == "" && v == "" {
						g, v = gv.Group, gv.Version
					}
					sd := apidiscoveryv2.APISubresourceDiscovery{Subresource: sub, Verbs: ar.Verbs}
					if ar.Kind != "" {
						sd.ResponseKind = &metav1.GroupVersionKind{Group: g, Version: v, Kind: ar.Kind}
					}
					byName[parent].Subresources = append(byName[parent].Subresources, sd)
				}
				gd.Versions = append(gd.Versions, vd)
			}
			list.Items = append(list.Items, gd)
		}
		return mustJSON(list)
	}
	d.aggCore = agg([]string{""})
	d.aggGroups = agg(c.Groups())
	for _, r := range c.All() {
		gv := r.GVR.GroupVersion()
		if _, ok := d.resources[gv.String()]; ok {
			continue
		}
		l, _ := c.Discovery(gv)
		d.resources[gv.String()] = mustJSON(l)
	}
	return d
}

func wantsAggregated(accept string) bool {
	for _, mt := range parseAccept(accept) {
		if mt.typ == mimeJSON && mt.params["g"] == "apidiscovery.k8s.io" && mt.params["v"] == "v2" && mt.params["as"] == "APIGroupDiscoveryList" {
			return true
		}
	}
	return false
}

// serveDiscovery handles /api, /apis, /api/v1, /apis/{g}, /apis/{g}/{v}. It returns false when
// the path is not a discovery path.
func (s *Server) serveDiscovery(w http.ResponseWriter, r *http.Request, path string) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case len(parts) == 1 && parts[0] == "api":
		if wantsAggregated(r.Header.Get("Accept")) {
			writeRaw(w, http.StatusOK, aggregatedV2, s.disc.aggCore)
			return true
		}
		host := r.Host
		writeJSON(w, http.StatusOK, &metav1.APIVersions{
			TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"},
			ServerAddressByClientCIDRs: []metav1.ServerAddressByClientCIDR{{ClientCIDR: "0.0.0.0/0", ServerAddress: host}},
		})
		return true
	case len(parts) == 1 && parts[0] == "apis":
		if wantsAggregated(r.Header.Get("Accept")) {
			writeRaw(w, http.StatusOK, aggregatedV2, s.disc.aggGroups)
			return true
		}
		writeRaw(w, http.StatusOK, mimeJSON, s.disc.groupList)
		return true
	case len(parts) == 2 && parts[0] == "api":
		if b, ok := s.disc.resources[parts[1]]; ok && parts[1] == "v1" {
			writeRaw(w, http.StatusOK, mimeJSON, b)
			return true
		}
	case len(parts) == 2 && parts[0] == "apis":
		if b, ok := s.disc.groups[parts[1]]; ok {
			writeRaw(w, http.StatusOK, mimeJSON, b)
			return true
		}
	case len(parts) == 3 && parts[0] == "apis":
		gv := schema.GroupVersion{Group: parts[1], Version: parts[2]}
		if b, ok := s.disc.resources[gv.String()]; ok {
			writeRaw(w, http.StatusOK, mimeJSON, b)
			return true
		}
	}
	return false
}
