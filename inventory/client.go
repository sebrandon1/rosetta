// Package inventory resolves series identities against the O2IMS cluster and
// inventory APIs of an O-Cloud Manager hub. Resolver implements
// project.Resolver.
package inventory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sebrandon1/go-toolbox/httpx"
	"github.com/sebrandon1/go-toolbox/retry"
)

// API path prefixes, as served by oran-o2ims (internal/service/cluster and
// internal/service/resources openapi.yaml).
const (
	ClusterAPIPath   = "O2ims_infrastructureCluster/v1"
	InventoryAPIPath = "O2ims_infrastructureInventory/v2"
)

// NilID is the all-zero UUID that O2IMS reports for a ClusterResource with no
// inventory resource, which happens when O-Cloud Manager did not provision
// the hardware.
const NilID = "00000000-0000-0000-0000-000000000000"

// NodeCluster is the part of an O2IMS NodeCluster the resolver uses.
type NodeCluster struct {
	ID                 string   `json:"nodeClusterId"`
	Name               string   `json:"name"`
	TypeID             string   `json:"nodeClusterTypeId"`
	ClusterResourceIDs []string `json:"clusterResourceIds"`
}

// ClusterResource is the part of an O2IMS ClusterResource the resolver uses.
type ClusterResource struct {
	ID         string `json:"clusterResourceId"`
	Name       string `json:"name"`
	TypeID     string `json:"clusterResourceTypeId"`
	ResourceID string `json:"resourceId"`
}

// ResourcePool is the part of an O2IMS ResourcePool the resolver uses.
type ResourcePool struct {
	ID string `json:"resourcePoolId"`
}

// Resource is the part of an O2IMS inventory Resource the resolver uses.
type Resource struct {
	ID     string `json:"resourceId"`
	TypeID string `json:"resourceTypeId"`
	Name   string `json:"name"`
}

// defaultHTTP is shared by Clients with no HTTP client, so connections are reused.
var defaultHTTP = httpx.NewHTTPClient(httpx.Options{})

// Client reads the O2IMS cluster and inventory APIs.
//
// The list endpoints return a plain JSON array: the oran-o2ims API defines no
// paging marker, so each list is one request.
type Client struct {
	// BaseURL is the API root that serves the cluster API, e.g. the O2IMS
	// route https://o2ims.apps.<hub>.
	BaseURL string
	// InventoryBaseURL serves the inventory API. Empty means BaseURL, which
	// is right behind the O2IMS route; set it when the two servers are
	// reached separately (for example through two port-forwards).
	InventoryBaseURL string
	// HTTP carries the TLS config and timeouts. Nil means a default httpx client.
	HTTP *http.Client
	// Token, when set, is sent as a bearer token.
	Token string
	// MaxResponseBytes caps each response body. Zero means httpx.DefaultMaxResponseBytes.
	MaxResponseBytes int64
	// Retry tunes retries of transient failures (429, 5xx, transport errors).
	Retry []retry.HTTPOption
}

// NewClient builds a Client whose HTTP client comes from httpx.NewHTTPClient.
func NewClient(baseURL, token string, opts httpx.Options) *Client { //nolint:gocritic // copied once at construction
	return &Client{BaseURL: baseURL, Token: token, HTTP: httpx.NewHTTPClient(opts)}
}

// NodeClusters lists every NodeCluster.
func (c *Client) NodeClusters(ctx context.Context) ([]NodeCluster, error) {
	var out []NodeCluster
	return out, c.list(ctx, c.BaseURL, &out, ClusterAPIPath, "nodeClusters")
}

// ClusterResources lists every ClusterResource.
func (c *Client) ClusterResources(ctx context.Context) ([]ClusterResource, error) {
	var out []ClusterResource
	return out, c.list(ctx, c.BaseURL, &out, ClusterAPIPath, "clusterResources")
}

// ResourcePools lists every inventory ResourcePool.
func (c *Client) ResourcePools(ctx context.Context) ([]ResourcePool, error) {
	var out []ResourcePool
	return out, c.list(ctx, c.inventoryURL(), &out, InventoryAPIPath, "resourcePools")
}

// Resources lists the inventory Resources of one pool.
func (c *Client) Resources(ctx context.Context, poolID string) ([]Resource, error) {
	var out []Resource
	return out, c.list(ctx, c.inventoryURL(), &out, InventoryAPIPath, "resourcePools", poolID, "resources")
}

func (c *Client) inventoryURL() string {
	if c.InventoryBaseURL != "" {
		return c.InventoryBaseURL
	}
	return c.BaseURL
}

// list GETs one list endpoint and decodes the JSON array into out.
func (c *Client) list(ctx context.Context, base string, out any, path ...string) error {
	u := httpx.JoinPath(base, path...)
	req, err := httpx.NewRequest(ctx, http.MethodGet, u)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTP
	if hc == nil {
		hc = defaultHTTP
	}
	resp, err := retry.Do(ctx, hc, req, retryOptions(c.Retry)...)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := httpx.ReadLimited(resp.Body, c.MaxResponseBytes)
	if err != nil {
		return err
	}
	if err := httpx.CheckStatus(resp, body); err != nil {
		return fmt.Errorf("inventory GET %s: %w", u, err)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("inventory GET %s: decode: %w", u, err)
	}
	return nil
}

// retryOptions puts rosetta's defaults first so caller-supplied options win.
// Certificate and DNS failures cannot succeed on retry.
func retryOptions(caller []retry.HTTPOption) []retry.HTTPOption {
	return append([]retry.HTTPOption{retry.WithoutPermanentTransportRetries()}, caller...)
}
