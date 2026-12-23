package apiserver

import "testing"

func TestHostCluster(t *testing.T) {
	s := &Server{opts: Options{ClusterDomain: "kwoi.localhost"}, url: "https://127.0.0.1:6443"}
	for host, want := range map[string]string{
		"a.kwoi.localhost:6443": "a", "A.KWOI.localhost": "a", "c-1.kwoi.localhost.": "c-1",
		"kwoi.localhost": "", "x.y.kwoi.localhost": "", "a.other.localhost": "", "127.0.0.1:6443": "", "[::1]:6443": "",
	} {
		name, ok := s.hostCluster(host)
		if name != want || ok != (want != "") {
			t.Errorf("%s: got %q %v, want %q", host, name, ok, want)
		}
	}
	if got := s.ClusterHostURL("a"); got != "https://a.kwoi.localhost:6443" {
		t.Errorf("host URL %s", got)
	}
	s.url = "https://kwoi.example.com"
	if got := s.ClusterHostURL("a"); got != "https://a.kwoi.localhost" {
		t.Errorf("host URL without port %s", got)
	}
	off := &Server{url: "https://127.0.0.1:6443"}
	if _, ok := off.hostCluster("a.kwoi.localhost"); ok || off.ClusterHostURL("a") != "" {
		t.Error("hostname routing active without a cluster domain")
	}
}

func TestCredentialsForRouting(t *testing.T) {
	cr := Credentials{Name: "a", Server: "https://h/clusters/a", HostServer: "https://a.d"}
	for routing, want := range map[string]string{"": cr.Server, RoutingPath: cr.Server, RoutingHost: cr.HostServer} {
		got, err := cr.ForRouting(routing)
		if err != nil || got.Server != want {
			t.Errorf("%q: %v %s", routing, err, got.Server)
		}
	}
	if _, err := cr.ForRouting("dns"); err == nil {
		t.Error("unknown routing accepted")
	}
	cr.HostServer = ""
	if _, err := cr.ForRouting(RoutingHost); err == nil {
		t.Error("host routing without cluster domain accepted")
	}
}
