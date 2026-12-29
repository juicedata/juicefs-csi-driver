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
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

func TestEscapeBashStr(t *testing.T) {
	cases := [][]string{
		{"abc", "abc"},
		{"test-volume", "test-volume"},
		{"http://minio.kube-system:9000/minio/dynamic-ce", "http://minio.kube-system:9000/minio/dynamic-ce"},
		{"$(cat /proc/self/status | grep CapEff > /test.txt)", "'$(cat /proc/self/status | grep CapEff > /test.txt)'"},
		{"hel`cat /proc/self/status`lo", "'hel`cat /proc/self/status`lo'"},
		{`'h'el$(cat /proc/self/status)lo`, `''\''h'\''el$(cat /proc/self/status)lo'`},
		{`\'h\'el$(cat /proc/self/status)lo`, `'\'\''h\'\''el$(cat /proc/self/status)lo'`},
		{`$'h'el$(cat /proc/self/status)lo`, `'$'\''h'\''el$(cat /proc/self/status)lo'`},
		{`hel\$(cat /proc/self/status)lo`, `'hel\$(cat /proc/self/status)lo'`},
		{`hel\\$(cat /proc/self/status)lo`, `'hel\\$(cat /proc/self/status)lo'`},
	}
	for _, c := range cases {
		escaped := EscapeBashStr(c[0])
		if escaped != c[1] {
			t.Errorf("escapeBashVar(%s) = %s, want %s", c[0], escaped, c[1])
		}
		output, err := exec.Command("bash", "-c", fmt.Sprintf("echo %s", escaped)).CombinedOutput()
		if err != nil {
			t.Errorf("exec `bash -c echo %s`: %s", escaped, err)
		}
		outStr := strings.TrimSpace(string(output))
		if c[0] != outStr {
			t.Errorf(`echo(%s) = %s, want %s`, escaped, outStr, c[0])
		}
	}
}

func TestEscapeKubeEnv(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "exec /sbin/mount.juicefs myfs /jfs/pv-1 -o foreground", "exec /sbin/mount.juicefs myfs /jfs/pv-1 -o foreground"},
		{"shell-env-placeholder", "exec /bin/mount.juicefs ${metaurl} /jfs/pv-1 -o metrics=0.0.0.0:9567", "exec /bin/mount.juicefs ${metaurl} /jfs/pv-1 -o metrics=0.0.0.0:9567"},
		{"kube-var-expansion", "cp '/etc/juicefs/a$(X).conf' /root/.juicefs", "cp '/etc/juicefs/a$$(X).conf' /root/.juicefs"},
		{"double-dollar-var", "'subdir=/$$(X)'", "'subdir=/$$$$(X)'"},
		{"mixed-shell-and-kube", "exec /bin/mount.juicefs ${metaurl} /jfs/pv-1 -o 'subdir=/$(X),metrics=0.0.0.0:9567'", "exec /bin/mount.juicefs ${metaurl} /jfs/pv-1 -o 'subdir=/$$(X),metrics=0.0.0.0:9567'"},
		{"dollar-before-brace", "'$${foo}'", "'$$${foo}'"},
		{"trailing-dollar", "'abc$'", "'abc$$'"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := EscapeKubeEnv(c.in)
			if got != c.want {
				t.Fatalf("EscapeKubeEnv(%q) = %q, want %q", c.in, got, c.want)
			}
			if roundTrip := UnescapeKubeEnv(got); roundTrip != c.in {
				t.Fatalf("UnescapeKubeEnv(%q) = %q, want %q", got, roundTrip, c.in)
			}
		})
	}
}
