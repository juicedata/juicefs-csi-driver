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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListMountImageTags(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		assert.Equal(t, "last_updated", r.URL.Query().Get("ordering"))
		name := r.URL.Query().Get("name")
		w.Header().Set("Content-Type", "application/json")
		switch name {
		case "ce-":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]string{
					{"name": "ce-v1.4.2", "last_updated": "2026-12-10T00:00:00Z"},
					{"name": "ce-nightly", "last_updated": "2026-12-11T00:00:00Z"},
				},
			})
		case "1.4":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]string{
					{"name": "ce-v1.4.2", "last_updated": "2026-12-10T00:00:00Z"},
					{"name": "ee-5.1.4-abc", "last_updated": "2026-12-09T00:00:00Z"},
					{"name": "ce-v1.4.1", "last_updated": "2026-12-08T00:00:00Z"},
				},
			})
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	api := &API{
		imageTags: imageTagCache{
			baseURL:    srv.URL,
			httpClient: srv.Client(),
		},
	}
	router := gin.New()
	router.GET("/api/v1/images/mount-tags", api.listMountImageTags())

	t.Run("filters by edition and caches results", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/images/mount-tags?edition=ce&q=1.4", nil)
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)

		var resp MountImageTagsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.False(t, resp.Unavailable)
		assert.Equal(t, dockerHubMountRepo, resp.Repository)
		require.Len(t, resp.Tags, 2)
		assert.Equal(t, "juicedata/mount:ce-v1.4.2", resp.Tags[0].Image)
		assert.Equal(t, "juicedata/mount:ce-v1.4.1", resp.Tags[1].Image)
		assert.Equal(t, int32(1), hits.Load())

		// Second identical request should hit the cache.
		w2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodGet, "/api/v1/images/mount-tags?edition=ce&q=1.4", nil)
		router.ServeHTTP(w2, req2)
		require.Equal(t, http.StatusOK, w2.Code)
		assert.Equal(t, int32(1), hits.Load())
	})

	t.Run("default empty query uses edition prefix", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/images/mount-tags?edition=ce", nil)
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)

		var resp MountImageTagsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Len(t, resp.Tags, 2)
		assert.Equal(t, "ce-v1.4.2", resp.Tags[0].Name)
	})

	t.Run("upstream failure returns graceful unavailable response", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/images/mount-tags?edition=ee&q=fail", nil)
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)

		var resp MountImageTagsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.True(t, resp.Unavailable)
		assert.Empty(t, resp.Tags)
	})

	t.Run("invalid edition returns 400", func(t *testing.T) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/images/mount-tags?edition=unknown", nil)
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
}
