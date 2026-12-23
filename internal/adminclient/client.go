// Package adminclient is a small client for the KWOI admin API (/kwoi/v1).
package adminclient

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kwoi.dev/kwoi/internal/apiserver"
	"kwoi.dev/kwoi/internal/app"
	"kwoi.dev/kwoi/internal/scenario"
)

// Client talks to the admin API.
type Client struct {
	Server string
	token  string
	http   *http.Client
}

// DefaultDataDir returns $KWOI_DATA_DIR or ~/.kwoi.
func DefaultDataDir() string {
	if d := os.Getenv("KWOI_DATA_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".kwoi"
	}
	return filepath.Join(home, ".kwoi")
}

// FromDataDir loads admin.json written by `kwoi serve`.
func FromDataDir(dir string) (*Client, error) {
	b, err := os.ReadFile(filepath.Join(dir, "admin.json"))
	if err != nil {
		return nil, fmt.Errorf("cannot read admin credentials (is `kwoi serve` running with --data-dir %s?): %w", dir, err)
	}
	var f app.AdminFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	return New(f.Server, f.CAData, f.Token)
}

// SetTimeout sets the timeout of each request.
func (c *Client) SetTimeout(d time.Duration) { c.http.Timeout = d }

// New creates a client.
func New(server string, caPEM []byte, token string) (*Client, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("invalid CA data")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true}
	return &Client{Server: server, token: token, http: &http.Client{Transport: tr, Timeout: 10 * time.Minute}}, nil
}

func (c *Client) do(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.Server+"/kwoi/v1"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		// The admin API answers errors as metav1.Status: return them as typed API errors
		// (apierrors.IsNotFound, IsConflict, ...) with the HTTP status in the message.
		var st metav1.Status
		if json.Unmarshal(b, &st) == nil && st.Message != "" {
			st.Message = fmt.Sprintf("%s (HTTP %d)", st.Message, resp.StatusCode)
			if st.Code == 0 {
				st.Code = int32(resp.StatusCode)
			}
			return &apierrors.StatusError{ErrStatus: st}
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, b)
	}
	if out == nil {
		return nil
	}
	if raw, ok := out.(*[]byte); ok {
		*raw = b
		return nil
	}
	return json.Unmarshal(b, out)
}

func (c *Client) CreateCluster(spec apiserver.ClusterSpec) (*apiserver.ClusterInfo, error) {
	out := &apiserver.ClusterInfo{}
	return out, c.do(http.MethodPost, "/clusters", spec, out)
}

func (c *Client) BulkCreate(b apiserver.BulkCreate) (*apiserver.BulkResult, error) {
	out := &apiserver.BulkResult{}
	return out, c.do(http.MethodPost, "/clusters:bulk", b, out)
}

func (c *Client) ListClusters() ([]apiserver.ClusterInfo, error) {
	var out []apiserver.ClusterInfo
	return out, c.do(http.MethodGet, "/clusters", nil, &out)
}

func (c *Client) GetCluster(name string) (*apiserver.ClusterInfo, error) {
	out := &apiserver.ClusterInfo{}
	return out, c.do(http.MethodGet, "/clusters/"+url.PathEscape(name), nil, out)
}

func (c *Client) UpdateCluster(name string, spec apiserver.ClusterSpec) (*apiserver.ClusterInfo, error) {
	out := &apiserver.ClusterInfo{}
	return out, c.do(http.MethodPatch, "/clusters/"+url.PathEscape(name), spec, out)
}

func (c *Client) DeleteCluster(name string) error {
	return c.do(http.MethodDelete, "/clusters/"+url.PathEscape(name), nil, nil)
}

func (c *Client) DeleteClusters(all bool, prefix string) (*apiserver.BulkResult, error) {
	out := &apiserver.BulkResult{}
	q := url.Values{}
	if all {
		q.Set("all", "true")
	}
	if prefix != "" {
		q.Set("prefix", prefix)
	}
	return out, c.do(http.MethodDelete, "/clusters?"+q.Encode(), nil, out)
}

func (c *Client) ResetCluster(name string) error {
	return c.do(http.MethodPost, "/clusters/"+url.PathEscape(name)+"/reset", nil, nil)
}

// ClusterAction runs a one-shot admin action (watch-reset, expire-history) on a cluster.
// StartScenario starts a failure or latency scenario (task 16).
func (c *Client) StartScenario(spec scenario.Spec) (*scenario.Scenario, error) {
	out := &scenario.Scenario{}
	return out, c.do(http.MethodPost, "/scenarios", spec, out)
}

// ListScenarios returns the active scenarios.
func (c *Client) ListScenarios() ([]scenario.Scenario, error) {
	var out []scenario.Scenario
	return out, c.do(http.MethodGet, "/scenarios", nil, &out)
}

// GetScenario returns one scenario with its target clusters.
func (c *Client) GetScenario(id string) (*scenario.Scenario, error) {
	out := &scenario.Scenario{}
	return out, c.do(http.MethodGet, "/scenarios/"+url.PathEscape(id), nil, out)
}

// StopScenario stops a scenario and reverts its clusters.
func (c *Client) StopScenario(id string) error {
	return c.do(http.MethodDelete, "/scenarios/"+url.PathEscape(id), nil, nil)
}

func (c *Client) ClusterAction(name, action string) error {
	return c.do(http.MethodPost, "/clusters/"+url.PathEscape(name)+"/"+action, nil, nil)
}

func (c *Client) Kubeconfig(name string) ([]byte, error) {
	var out []byte
	return out, c.do(http.MethodGet, "/clusters/"+url.PathEscape(name)+"/kubeconfig", nil, &out)
}

func (c *Client) Credentials(name string) (*apiserver.Credentials, error) {
	out := &apiserver.Credentials{}
	return out, c.do(http.MethodGet, "/clusters/"+url.PathEscape(name)+"/credentials", nil, out)
}

func (c *Client) AllCredentials(prefix string) ([]apiserver.Credentials, error) {
	var out []apiserver.Credentials
	return out, c.do(http.MethodGet, "/credentials?prefix="+url.QueryEscape(prefix), nil, &out)
}

// Stats returns aggregate server statistics; gc forces a garbage collection first so heap
// numbers reflect live data.
func (c *Client) Stats(gc bool) (*apiserver.Stats, error) {
	out := &apiserver.Stats{}
	path := "/stats"
	if gc {
		path += "?gc=true"
	}
	return out, c.do(http.MethodGet, path, nil, out)
}

// RawMetrics returns the Prometheus text exposition of the server.
func (c *Client) RawMetrics() (string, error) {
	resp, err := c.http.Get(c.Server + "/metrics")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}
