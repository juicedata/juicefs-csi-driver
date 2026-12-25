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

package builder

import (
	"reflect"
	"strings"
	"testing"

	"github.com/juicedata/juicefs-csi-driver/pkg/config"
)

func TestBaseBuilder_GetEnvKey(t *testing.T) {
	type fields struct {
		jfsSetting *config.JfsSetting
	}
	tests := []struct {
		name   string
		fields fields
		want   []string
	}{
		{
			name: "test",
			fields: fields{
				jfsSetting: &config.JfsSetting{
					MetaUrl:    "redis://",
					SecretKey:  "test_secret",
					SecretKey2: "test_secret2",
					Token:      "test_token",
					Passphrase: "test_passphrase",
					Envs:       map[string]string{"a": "b"},
				},
			},
			want: []string{
				"metaurl", "secretkey", "secretkey2", "token", "passphrase", "a",
			},
		},
		{
			name: "with session-token in format-options",
			fields: fields{
				jfsSetting: &config.JfsSetting{
					MetaUrl:       "redis://",
					FormatOptions: "session-token=xxx=xx=",
				},
			},
			want: []string{
				"metaurl", "sessiontoken",
			},
		},
		{
			name: "with initconfig",
			fields: fields{
				jfsSetting: &config.JfsSetting{
					InitConfig:    "{\"name\":\"test\"}",
					SecretKey:     "test_secret",
					SecretKey2:    "test_secret2",
					Token:         "test_token",
					Passphrase:    "test_passphrase",
					FormatOptions: "session-token=xxx",
					Envs:          map[string]string{"a": "b"},
				},
			},
			want: []string{
				"a",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &BaseBuilder{
				jfsSetting: tt.fields.jfsSetting,
			}
			if got := r.GetEnvKey(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("GetEnvKey() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBaseBuilder_NewSecretLimitsQuotaSetDuration(t *testing.T) {
	secret := (&BaseBuilder{
		jfsSetting: &config.JfsSetting{Attr: &config.PodAttr{}},
	}).NewSecret()
	script := secret.StringData[checkMountScriptName]

	for _, command := range []string{
		"timeout 5 /usr/local/bin/juicefs quota set",
		"timeout 5 /usr/bin/juicefs quota set",
	} {
		if !strings.Contains(script, command) {
			t.Fatalf("check mount script does not limit quota set command %q", command)
		}
	}
}

func TestBaseBuilder_NewSecretSessionToken(t *testing.T) {
	setting := &config.JfsSetting{
		FormatOptions: "session-token=my-secret-token=123=",
		Attr:          &config.PodAttr{},
	}
	secret := (&BaseBuilder{jfsSetting: setting}).NewSecret()

	if got := secret.StringData["sessiontoken"]; got != "my-secret-token=123=" {
		t.Fatalf("NewSecret() sessiontoken = %q, want %q", got, "my-secret-token=123=")
	}
	if got := secret.StringData["session-token"]; got != "my-secret-token=123=" {
		t.Fatalf("NewSecret() session-token = %q, want %q", got, "my-secret-token=123=")
	}

	options, err := setting.ParseFormatOptions()
	if err != nil {
		t.Fatalf("ParseFormatOptions() unexpected error: %v", err)
	}
	stripped := setting.StripFormatOptions(options, []string{"session-token"})
	if got := strings.Join(stripped, " "); got != "--session-token=${sessiontoken}" {
		t.Fatalf("StripFormatOptions() = %q, want %q", got, "--session-token=${sessiontoken}")
	}
}
