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

package main

import (
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
)

const assetsSegment = "/assets/"

func staticHandler(staticDir string) gin.HandlerFunc {
	assets := gin.Dir(filepath.Join(staticDir, "assets"), false)
	index := filepath.Join(staticDir, "index.html")
	return func(c *gin.Context) {
		p := c.Request.URL.Path
		if _, name, ok := strings.Cut(p, assetsSegment); ok {
			c.FileFromFS(name, assets)
			return
		}
		if strings.HasPrefix(p, "/api") {
			return
		}
		c.File(index)
	}
}
