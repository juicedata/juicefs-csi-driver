/*
 Copyright 2023 Juicedata Inc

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

package security

import (
	"strings"
)

// EscapeBashStr escapes a string so it is safe to embed as a single shell word
// in POSIX sh (including dash) and bash commands.
// Non-empty strings containing only safe unquoted ASCII characters are returned
// unchanged; empty strings are quoted as an empty single-quoted word and all
// other strings are wrapped in POSIX single quotes with internal single quotes
// escaped.
func EscapeBashStr(s string) string {
	if s == "" {
		return "''"
	}
	if isSafeShellWord(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// UnescapeBashStr reverses EscapeBashStr (POSIX single-quoted words) as well as
// legacy ANSI-C quoted words.
func UnescapeBashStr(s string) string {
	if len(s) >= 3 && strings.HasPrefix(s, "$'") && strings.HasSuffix(s, "'") {
		inner := s[2 : len(s)-1]
		var b strings.Builder
		b.Grow(len(inner))
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\\' && i+1 < len(inner) {
				i++
			}
			b.WriteByte(inner[i])
		}
		return b.String()
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], `'\''`, `'`)
	}
	return s
}

// EscapeKubeEnv escapes literal dollar signs in a Kubernetes Container.Command
// script so kubelet does not perform $(VAR) expansion before invoking sh.
// Shell variable placeholders using ${...} are preserved untouched.
func EscapeKubeEnv(s string) string {
	if !strings.ContainsRune(s, '$') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i := 0; i < len(s); i++ {
		if s[i] == '$' && (i+1 >= len(s) || s[i+1] != '{') {
			b.WriteString("$$")
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// UnescapeKubeEnv reverses EscapeKubeEnv on an argument read back from a
// Kubernetes Container.Command string.
func UnescapeKubeEnv(s string) string {
	if !strings.Contains(s, "$$") {
		return s
	}
	return strings.ReplaceAll(s, "$$", "$")
}

func isSafeShellWord(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '_', '-', '.', '/', ':', '@', '+', '=', ',', '%':
			continue
		default:
			return false
		}
	}
	return true
}
