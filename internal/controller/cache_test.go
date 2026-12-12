/*
Copyright 2026.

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

package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
)

var testCacheRef = &actionsv1alpha1.RunnerCacheRef{
	URL:       "http://linux-cache.ci.svc:4000",
	SecretRef: actionsv1alpha1.SecretKeyRef{Name: "linux-cache", Key: CacheSecretKey},
}

func parseConfig(t *testing.T, s string) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := yaml.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("output is not YAML: %v\n%s", err, s)
	}
	return out
}

func TestRunnerConfigWithCache(t *testing.T) {
	t.Run("no user config", func(t *testing.T) {
		out, err := runnerConfigWithCache("", testCacheRef)
		if err != nil {
			t.Fatal(err)
		}
		cache := parseConfig(t, out)["cache"].(map[string]any)
		if cache["enabled"] != true || cache["external_server"] != testCacheRef.URL ||
			cache["secret_url"] != "file:/run/forgejo-runner/cache-secret" {
			t.Errorf("cache section = %v", cache)
		}
		if _, ok := parseConfig(t, out)["log"]; !ok {
			t.Errorf("log section missing:\n%s", out)
		}
	})

	t.Run("keeps the user's settings, but not their secret", func(t *testing.T) {
		in := "runner:\n  timeout: 3h\ncontainer:\n  privileged: true\n" +
			"cache:\n  proxy_port: 4001\n  secret: mine\n  external_server: http://elsewhere/\nlog:\n  level: debug\n"
		out, err := runnerConfigWithCache(in, testCacheRef)
		if err != nil {
			t.Fatal(err)
		}
		cfg := parseConfig(t, out)
		if cfg["runner"].(map[string]any)["timeout"] != "3h" || cfg["container"].(map[string]any)["privileged"] != true {
			t.Errorf("user settings lost:\n%s", out)
		}
		if cfg["log"].(map[string]any)["level"] != "debug" {
			t.Errorf("user log level lost:\n%s", out)
		}
		cache := cfg["cache"].(map[string]any)
		if _, ok := cache["secret"]; ok {
			t.Errorf("user secret kept: secret and secret_url are mutually exclusive")
		}
		if cache["external_server"] != testCacheRef.URL || cache["proxy_port"] != float64(4001) {
			t.Errorf("cache section = %v", cache)
		}
	})

	t.Run("rejects a config that isn't YAML", func(t *testing.T) {
		_, err := runnerConfigWithCache("runner: [unclosed", testCacheRef)
		if !errors.Is(err, errInvalidConfig) {
			t.Fatalf("err = %v, want errInvalidConfig", err)
		}
	})
}

func TestTemplateHashWithCache(t *testing.T) {
	tmpl := &actionsv1alpha1.RunnerTemplate{Labels: []string{"docker:docker://node:24"}}
	b, _ := json.Marshal(tmpl)
	sum := sha256.Sum256(b)
	if got, want := templateHash(tmpl, nil), hex.EncodeToString(sum[:])[:10]; got != want {
		t.Errorf("hash without cache changed: %s, want %s (it would replace every idle runner on upgrade)", got, want)
	}
	if templateHash(tmpl, nil) == templateHash(tmpl, testCacheRef) {
		t.Error("turning the cache on must change the hash, so idle runners pick it up")
	}
}

func TestCacheObjects(t *testing.T) {
	rss := &actionsv1alpha1.RunnerScaleSet{
		ObjectMeta: metav1.ObjectMeta{Name: "linux", Namespace: "ci"},
		Spec: actionsv1alpha1.RunnerScaleSetSpec{
			RunnerTemplate: actionsv1alpha1.RunnerTemplate{RunnerImage: "runner:13"},
			Cache: &actionsv1alpha1.CacheConfig{
				NodeSelector: map[string]string{"kubernetes.io/hostname": "worker"},
			},
		},
	}

	if ref := runnerCacheRef(rss); ref.URL != "http://linux-cache.ci.svc:4000" || ref.SecretRef.Name != "linux-cache" {
		t.Errorf("runnerCacheRef = %+v", ref)
	}
	if got := cachePVC(rss).Spec.Resources.Requests[corev1.ResourceStorage]; got.String() != "10Gi" {
		t.Errorf("default size = %s, want 10Gi", got.String())
	}

	dep := cacheDeployment(rss)
	if dep.Spec.Strategy.Type != "Recreate" || *dep.Spec.Replicas != 1 {
		t.Error("the cache server must be a single Recreate replica: its index is a single-writer database")
	}
	pod := dep.Spec.Template.Spec
	if pod.NodeSelector["kubernetes.io/hostname"] != "worker" {
		t.Errorf("nodeSelector not applied: %v", pod.NodeSelector)
	}
	c := pod.Containers[0]
	if c.Image != "runner:13" {
		t.Errorf("image = %s", c.Image)
	}
	cmd := strings.Join(c.Command, " ")
	if cmd != "forgejo-runner --config /run/forgejo-cache/config.yaml cache-server --dir /cache --port 4000" {
		t.Errorf("command = %s", cmd)
	}
	if strings.Contains(cmd, "--secret") {
		t.Error("the secret must come from the config file, not the command line")
	}

	secret, err := newCacheSecret()
	if err != nil {
		t.Fatal(err)
	}
	if len(secret[CacheSecretKey]) != 64 {
		t.Errorf("secret length = %d, want 64 hex characters", len(secret[CacheSecretKey]))
	}
	if !strings.Contains(string(secret[cacheConfigKey]), "secret_url: file:/run/forgejo-cache/secret") {
		t.Errorf("config = %s", secret[cacheConfigKey])
	}

	from := cacheNetworkPolicy(rss).Spec.Ingress[0].From[0].PodSelector
	if from.MatchLabels[LabelScaleSet] != "linux" || from.MatchExpressions[0].Key != LabelEphemeralRunner {
		t.Errorf("the policy must admit only the set's runner pods: %+v", from)
	}
}
