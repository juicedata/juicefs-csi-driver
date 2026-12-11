/*
 Copyright 2026 Juicedata Inc

 Licensed under the Apache License, Version 2.0 (the "License");
 you may not use this file except in compliance with the License.
 You may obtain a copy of the License at

     http://www.apache.org/licenses/LICENSE-2.0

 Unless required by applicable law or agreed to in writing, software
 distributed under the License is distributed on an "AS IS" BASIS,
 WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 See the License for the specific language governing permissions and
 limitations under the License.
*/

package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"
	"k8s.io/klog/v2"
)

const (
	dockerHubMountRepo    = "juicedata/mount"
	dockerHubTagsBaseURL  = "https://hub.docker.com/v2/repositories/" + dockerHubMountRepo + "/tags"
	imageTagCacheTTL      = 5 * time.Minute
	imageTagFailCacheTTL  = 30 * time.Second
	imageTagCacheMaxItems = 128
	dockerHubTimeout      = 5 * time.Second
	defaultImageTagLimit  = 30
	maxImageTagLimit      = 100
)

var (
	imageLog                   = klog.NewKlogr().WithName("images")
	defaultDockerHubHTTPClient = &http.Client{Timeout: dockerHubTimeout}
)

type MountImageTag struct {
	Name        string `json:"name"`
	Image       string `json:"image"`
	LastUpdated string `json:"lastUpdated,omitempty"`
}

type MountImageTagsResponse struct {
	Repository  string          `json:"repository"`
	Tags        []MountImageTag `json:"tags"`
	Unavailable bool            `json:"unavailable,omitempty"`
}

type imageTagCacheEntry struct {
	tags      []MountImageTag
	err       error
	expiresAt time.Time
}

type imageTagCache struct {
	mu         sync.Mutex
	entries    map[string]imageTagCacheEntry
	sf         singleflight.Group
	baseURL    string
	httpClient *http.Client
}

type dockerHubTagsPayload struct {
	Results []struct {
		Name        string `json:"name"`
		LastUpdated string `json:"last_updated"`
	} `json:"results"`
}

func (c *imageTagCache) get(key string) ([]MountImageTag, error, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return nil, nil, false
	}
	entry, ok := c.entries[key]
	if !ok || time.Now().After(entry.expiresAt) {
		delete(c.entries, key)
		return nil, nil, false
	}
	return entry.tags, entry.err, true
}

func (c *imageTagCache) set(key string, tags []MountImageTag, err error, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]imageTagCacheEntry)
	}
	now := time.Now()
	if len(c.entries) >= imageTagCacheMaxItems {
		for k, v := range c.entries {
			if now.After(v.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= imageTagCacheMaxItems {
			c.entries = make(map[string]imageTagCacheEntry)
		}
	}
	c.entries[key] = imageTagCacheEntry{
		tags:      tags,
		err:       err,
		expiresAt: now.Add(ttl),
	}
}

func (c *imageTagCache) fetch(ctx context.Context, edition, query string, limit int) ([]MountImageTag, error) {
	if limit <= 0 {
		limit = defaultImageTagLimit
	} else if limit > maxImageTagLimit {
		limit = maxImageTagLimit
	}
	cacheKey := fmt.Sprintf("%s|%s|%d", edition, strings.ToLower(query), limit)
	if cached, cachedErr, ok := c.get(cacheKey); ok {
		return cached, cachedErr
	}

	val, err, _ := c.sf.Do(cacheKey, func() (any, error) {
		if cached, cachedErr, ok := c.get(cacheKey); ok {
			return cached, cachedErr
		}
		tags, fetchErr := c.fetchUpstream(context.WithoutCancel(ctx), edition, query, limit)
		if fetchErr != nil {
			c.set(cacheKey, nil, fetchErr, imageTagFailCacheTTL)
			return nil, fetchErr
		}
		c.set(cacheKey, tags, nil, imageTagCacheTTL)
		return tags, nil
	})
	if err != nil {
		return nil, err
	}
	return val.([]MountImageTag), nil
}

func (c *imageTagCache) fetchUpstream(ctx context.Context, edition, query string, limit int) ([]MountImageTag, error) {
	baseURL := c.baseURL
	if baseURL == "" {
		baseURL = dockerHubTagsBaseURL
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}

	prefix := ""
	if edition != "" {
		prefix = edition + "-"
	}

	params := u.Query()
	params.Set("ordering", "last_updated")
	if query != "" {
		params.Set("name", query)
		params.Set("page_size", strconv.Itoa(maxImageTagLimit))
	} else {
		if prefix != "" {
			params.Set("name", prefix)
		}
		pageSize := limit
		if pageSize < 50 {
			pageSize = 50
		}
		params.Set("page_size", strconv.Itoa(pageSize))
	}
	u.RawQuery = params.Encode()

	client := c.httpClient
	if client == nil {
		client = defaultDockerHubHTTPClient
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("docker hub returned status %d", resp.StatusCode)
	}

	var payload dockerHubTagsPayload
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}

	capHint := len(payload.Results)
	if capHint > limit {
		capHint = limit
	}
	if capHint > maxImageTagLimit {
		capHint = maxImageTagLimit
	}
	tags := make([]MountImageTag, 0, capHint)
	for _, r := range payload.Results {
		if r.Name == "" {
			continue
		}
		if prefix != "" && !strings.HasPrefix(r.Name, prefix) {
			continue
		}
		tags = append(tags, MountImageTag{
			Name:        r.Name,
			Image:       dockerHubMountRepo + ":" + r.Name,
			LastUpdated: r.LastUpdated,
		})
		if len(tags) >= limit {
			break
		}
	}

	return tags, nil
}

func (api *API) listMountImageTags() gin.HandlerFunc {
	return func(c *gin.Context) {
		edition := strings.ToLower(strings.TrimSpace(c.Query("edition")))
		if edition != "" && edition != "ce" && edition != "ee" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "edition must be ce or ee"})
			return
		}

		query := strings.TrimSpace(c.Query("q"))
		limit := defaultImageTagLimit
		if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed <= 0 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be a positive integer"})
				return
			}
			if parsed > maxImageTagLimit {
				parsed = maxImageTagLimit
			}
			limit = parsed
		}

		tags, err := api.imageTags.fetch(c.Request.Context(), edition, query, limit)
		if err != nil {
			imageLog.V(1).Info("failed to query docker hub mount tags", "edition", edition, "query", query, "error", err)
			c.JSON(http.StatusOK, MountImageTagsResponse{
				Repository:  dockerHubMountRepo,
				Tags:        []MountImageTag{},
				Unavailable: true,
			})
			return
		}

		c.JSON(http.StatusOK, MountImageTagsResponse{
			Repository: dockerHubMountRepo,
			Tags:       tags,
		})
	}
}
