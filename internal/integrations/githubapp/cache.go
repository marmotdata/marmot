package githubapp

import (
	"crypto/sha256"
	"sync"
	"time"
)

// tokenCache keeps minted tokens for reuse until cacheMargin before they expire, so a busy pipeline does not mint one per call.
type tokenCache struct {
	mu   sync.Mutex
	max  int
	byID map[string]InstallationToken
}

func newTokenCache(max int) *tokenCache {
	return &tokenCache{max: max, byID: map[string]InstallationToken{}}
}

func cacheKey(grant string, write bool) string {
	h := sha256.New()
	h.Write([]byte(grant))
	if write {
		h.Write([]byte{1})
	} else {
		h.Write([]byte{0})
	}
	return string(h.Sum(nil))
}

func (c *tokenCache) get(key string, now time.Time) (InstallationToken, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.byID[key]
	if !ok || now.Add(cacheMargin).After(t.ExpiresAt) {
		return InstallationToken{}, false
	}
	return t, true
}

func (c *tokenCache) put(key string, t *InstallationToken, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.byID) >= c.max {
		for k, v := range c.byID {
			if now.Add(cacheMargin).After(v.ExpiresAt) {
				delete(c.byID, k)
			}
		}
		if len(c.byID) >= c.max {
			c.byID = map[string]InstallationToken{}
		}
	}
	c.byID[key] = *t
}

// drop forgets one token, which GitHub no longer takes.
func (c *tokenCache) drop(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.byID, key)
}

// clear drops every cached token, for when the App is changed or removed.
func (c *tokenCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byID = map[string]InstallationToken{}
}
