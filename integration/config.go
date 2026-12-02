//go:build integration

package integration

import (
	"crypto/tls"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/sebrandon1/go-toolbox/httpx"
	"github.com/sebrandon1/rosetta/thanos"
)

// config is the live-test environment, read once from the process.
type config struct {
	URL          string
	Mode         string // "kind" or "ocp"
	Token        string
	TLSInsecure  bool
	Cluster      string
	Node         string
	Seed         bool
	QueryTimeout time.Duration
	Concurrency  int
	Resolution   string // thanos.Client.MaxSourceResolution
	Partial      bool   // thanos.Client.AllowPartialResponse
}

func loadConfig() config {
	return config{
		URL:          os.Getenv("ROSETTA_INTEGRATION_URL"),
		Mode:         envOrDefault("ROSETTA_INTEGRATION_MODE", "kind"),
		Token:        os.Getenv("ROSETTA_INTEGRATION_TOKEN"),
		TLSInsecure:  envBool("ROSETTA_INTEGRATION_TLS_INSECURE"),
		Cluster:      envOrDefault("ROSETTA_INTEGRATION_CLUSTER", "rosetta-kind"),
		Node:         envOrDefault("ROSETTA_INTEGRATION_NODE", "rosetta-worker-0"),
		Seed:         envBool("ROSETTA_INTEGRATION_SEED"),
		QueryTimeout: envDuration("ROSETTA_INTEGRATION_QUERY_TIMEOUT", 30*time.Second),
		Concurrency:  envInt("ROSETTA_INTEGRATION_CONCURRENCY", 8),
		Resolution:   os.Getenv("ROSETTA_INTEGRATION_RESOLUTION"),
		Partial:      envBool("ROSETTA_INTEGRATION_PARTIAL_RESPONSE"),
	}
}

// client builds a thanos.Client for the configured endpoint. It uses only the
// existing go-toolbox httpx options, so no new module dependency is added.
func (c config) client() *thanos.Client {
	opts := httpx.Options{Timeout: c.QueryTimeout}
	if c.TLSInsecure {
		// The serving cert is for the service DNS name, not 127.0.0.1, so
		// verification cannot succeed through a port-forward.
		opts.TLSConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // local port-forward only
	}
	cl := thanos.NewClient(c.URL, c.Token, opts)
	cl.MaxSourceResolution = c.Resolution
	cl.AllowPartialResponse = c.Partial
	return cl
}

// skipUnlessLive skips the test when no endpoint is configured.
func skipUnlessLive(t *testing.T, c config) {
	t.Helper()
	if c.URL == "" {
		t.Skip("ROSETTA_INTEGRATION_URL not set; skipping live test")
	}
}

func envOrDefault(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envBool(k string) bool {
	v := os.Getenv(k)
	return v == "1" || v == "true"
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envDuration(k string, def time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}
