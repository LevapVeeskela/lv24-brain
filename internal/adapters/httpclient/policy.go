package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Server policy on the client (S4 §7): GET /v1/policy and its cache file in
// the per-user config directory.

var (
	_ ports.PolicySource       = (*Client)(nil)
	_ ports.PolicyCache        = (*FilePolicyCache)(nil)
	_ ports.PolicyFailureStore = (*FilePolicyCache)(nil)
)

// PolicyFailureFile records the last failed policy fetch beside the cache.
const PolicyFailureFile = "server-policy-failure.json"

// policyTempPrefix names the temp files of the policy cache.
const policyTempPrefix = ".server-policy-"

// policyErrorLabel starts the errors of the policy cache.
const policyErrorLabel = "policy cache"

// PolicyCacheFile is the name of the cached policy in the per-user config
// directory.
const PolicyCacheFile = "server-policy.json"

// maxPolicyCacheBytes bounds what LoadPolicy reads; a policy is a few
// hundred bytes.
const maxPolicyCacheBytes = 64 << 10

// policyCacheVersion is the format version of the cache file.
const policyCacheVersion = 1

// FetchPolicy reads GET /v1/policy. An older server without the route
// answers domain.ErrNotFound.
func (c *Client) FetchPolicy(ctx context.Context) (domain.ServerPolicy, error) {
	var policy domain.ServerPolicy
	if err := c.do(ctx, http.MethodGet, "/v1/policy", nil, nil, &policy); err != nil {
		if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrForbidden) {
			return domain.ServerPolicy{}, fmt.Errorf("%w: %w", ports.ErrPolicyAuth, err)
		}
		return domain.ServerPolicy{}, err
	}
	return policy, nil
}

// PolicyServer is the base URL of the server.
func (c *Client) PolicyServer() string { return c.baseURL }

// FilePolicyCache keeps the last fetched policy in dir/PolicyCacheFile,
// written atomically with user-only permissions. It holds the server URL,
// the fetch time and the policy; never a credential.
type FilePolicyCache struct {
	dir string
}

// NewFilePolicyCache returns the cache of the per-user config directory dir.
func NewFilePolicyCache(dir string) *FilePolicyCache {
	return &FilePolicyCache{dir: dir}
}

type policyCacheBody struct {
	Version int `json:"version"`
	ports.CachedPolicy
}

// LoadPolicy reads the cache; a missing, oversized or corrupt file is false.
func (c *FilePolicyCache) LoadPolicy() (ports.CachedPolicy, bool) {
	if c == nil || strings.TrimSpace(c.dir) == "" {
		return ports.CachedPolicy{}, false
	}
	raw, ok := c.read(PolicyCacheFile)
	if !ok {
		return ports.CachedPolicy{}, false
	}
	var body policyCacheBody
	if err := json.Unmarshal(raw, &body); err != nil || body.Version != policyCacheVersion {
		return ports.CachedPolicy{}, false
	}
	return body.CachedPolicy, true
}

// SavePolicy writes the cache atomically (temp file, then rename).
func (c *FilePolicyCache) SavePolicy(entry ports.CachedPolicy) error {
	if c == nil || strings.TrimSpace(c.dir) == "" {
		return errors.New("policy cache: no config directory")
	}
	raw, err := json.Marshal(policyCacheBody{Version: policyCacheVersion, CachedPolicy: entry})
	if err != nil {
		return fmt.Errorf("policy cache: encode: %w", err)
	}
	return c.write(PolicyCacheFile, raw)
}

func (c *FilePolicyCache) write(name string, raw []byte) error {
	if err := os.MkdirAll(c.dir, outboxDirMode); err != nil {
		return fmt.Errorf("policy cache: create directory: %w", err)
	}
	return writeAtomicAs(policyErrorLabel, policyTempPrefix, c.dir, name, raw)
}

type policyFailureBody struct {
	Version int `json:"version"`
	ports.PolicyFailure
}

// LoadPolicyFailure reads the last failed fetch; a missing or corrupt file
// is false.
func (c *FilePolicyCache) LoadPolicyFailure() (ports.PolicyFailure, bool) {
	if c == nil || strings.TrimSpace(c.dir) == "" {
		return ports.PolicyFailure{}, false
	}
	raw, ok := c.read(PolicyFailureFile)
	if !ok {
		return ports.PolicyFailure{}, false
	}
	var body policyFailureBody
	if err := json.Unmarshal(raw, &body); err != nil || body.Version != policyCacheVersion {
		return ports.PolicyFailure{}, false
	}
	return body.PolicyFailure, true
}

// SavePolicyFailure records a failed fetch (server and time only).
func (c *FilePolicyCache) SavePolicyFailure(failure ports.PolicyFailure) error {
	if c == nil || strings.TrimSpace(c.dir) == "" {
		return errors.New("policy cache: no config directory")
	}
	raw, err := json.Marshal(policyFailureBody{Version: policyCacheVersion, PolicyFailure: failure})
	if err != nil {
		return fmt.Errorf("policy cache: encode: %w", err)
	}
	return c.write(PolicyFailureFile, raw)
}

// ClearPolicyFailure removes the failure record.
func (c *FilePolicyCache) ClearPolicyFailure() error {
	return c.remove(PolicyFailureFile)
}

// RemovePolicy deletes the cache; a missing file is not an error.
func (c *FilePolicyCache) RemovePolicy() error {
	return c.remove(PolicyCacheFile)
}

// read returns the bytes of dir/name, at most maxPolicyCacheBytes.
func (c *FilePolicyCache) read(name string) ([]byte, bool) {
	file, err := os.Open(filepath.Join(c.dir, name))
	if err != nil {
		return nil, false
	}
	defer file.Close()
	raw := make([]byte, maxPolicyCacheBytes+1)
	n, _ := readFull(file, raw)
	if n == 0 || n > maxPolicyCacheBytes {
		return nil, false
	}
	return raw[:n], true
}

func (c *FilePolicyCache) remove(name string) error {
	if c == nil || strings.TrimSpace(c.dir) == "" {
		return nil
	}
	err := os.Remove(filepath.Join(c.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func readFull(file *os.File, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := file.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}
