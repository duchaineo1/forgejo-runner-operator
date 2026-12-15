package controller

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionsv1alpha1 "github.com/duchaineo1/forgejo-runner-operator/api/v1alpha1"
	"github.com/duchaineo1/forgejo-runner-operator/internal/forgejo"
)

// ForgejoClientFactory builds a Forgejo API client for a ForgejoConfig in a
// namespace. Tests swap it out to talk to a fake server.
type ForgejoClientFactory func(ctx context.Context, c client.Client, namespace string,
	cfg actionsv1alpha1.ForgejoConfig) (*forgejo.Client, error)

// NewForgejoClient reads the token (and CA bundle, if any) from the cluster
// and returns a client for cfg.
func NewForgejoClient(ctx context.Context, c client.Client, namespace string,
	cfg actionsv1alpha1.ForgejoConfig) (*forgejo.Client, error) {
	var secret corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: cfg.TokenSecretRef.Name}, &secret); err != nil {
		return nil, fmt.Errorf("reading token Secret %q: %w", cfg.TokenSecretRef.Name, err)
	}
	key := cfg.TokenSecretRef.Key
	if key == "" {
		key = "token"
	}
	token := strings.TrimSpace(string(secret.Data[key]))
	if token == "" {
		return nil, fmt.Errorf("token Secret %q has no key %q", cfg.TokenSecretRef.Name, key)
	}

	httpClient := &http.Client{Timeout: 30 * time.Second}
	if ref := cfg.CABundleRef; ref != nil {
		var cm corev1.ConfigMap
		if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, &cm); err != nil {
			return nil, fmt.Errorf("reading CA bundle ConfigMap %q: %w", ref.Name, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(cm.Data[ref.Key])) {
			return nil, fmt.Errorf("CA bundle ConfigMap %q key %q holds no PEM certificate", ref.Name, ref.Key)
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		httpClient.Transport = transport
	}
	fc, err := forgejo.NewClient(cfg.URL, token, httpClient)
	if err != nil {
		return nil, err
	}
	fc.SetObserver(observeForgejoRequest)
	return fc, nil
}

// forgejoScope converts the API scope to the client's.
func forgejoScope(s actionsv1alpha1.ForgejoScope) forgejo.Scope {
	return forgejo.Scope{Kind: forgejo.ScopeKind(s.Kind), Owner: s.Owner, Repository: s.Repository}
}
