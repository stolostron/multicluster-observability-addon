package handlers

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestProcessScrapeConfigs_SkipsRawScrapeConfigWithInvalidSelector(t *testing.T) {
	raw := func(name, selector string) *cooprometheusv1alpha1.ScrapeConfig {
		return &cooprometheusv1alpha1.ScrapeConfig{
			Name:        name,
			Namespace:   config.HubInstallNamespace,
			Labels:      map[string]string{"app.kubernetes.io/component": config.PlatformMetricsCollectorApp},
			Annotations: map[string]string{config.RawResolutionAnnotation: config.RawResolutionValue},
			Spec:        cooprometheusv1alpha1.ScrapeConfigSpec{Params: map[string][]string{"match[]": {selector}}},
		}
	}
	agent := &cooprometheusv1alpha1.PrometheusAgent{
		Spec: cooprometheusv1alpha1.PrometheusAgentSpec{CommonPrometheusFields: cooprometheusv1.CommonPrometheusFields{
			RemoteWrite: []cooprometheusv1.RemoteWriteSpec{{Name: ptr.To(config.RemoteWriteCfgName), URL: "https://hub.example.com/api/v1/receive"}},
		}},
	}

	o := &OptionsBuilder{Logger: logr.Discard()}
	var secrets []*corev1.Secret
	_, _, remoteWrites, err := o.processScrapeConfigs(
		context.Background(),
		[]*cooprometheusv1alpha1.ScrapeConfig{raw("bad", `{__name__=~"up"`), raw("good", `{__name__="up"}`)},
		agent, "ca", "cert", &secrets, false, "", nil,
	)
	require.NoError(t, err, "an invalid raw scrape config must not fail the manifests of the whole cluster")
	require.NotEmpty(t, remoteWrites, "valid raw scrape configs are still transpiled")
	for _, rw := range remoteWrites {
		require.NotNil(t, rw.Name)
		assert.NotContains(t, *rw.Name, "bad", "the invalid raw scrape config is skipped: %s", *rw.Name)
	}
}

func TestProcessScrapeConfigs_ExportsUntranspiledRawScrapeConfigAsIs(t *testing.T) {
	// On OpenShift without COO stack targets, raw scrape configs are not transpiled by MCOA but
	// exported as-is: an invalid selector is only flagged, not enforced.
	sc := &cooprometheusv1alpha1.ScrapeConfig{
		Name:        "bad",
		Namespace:   config.HubInstallNamespace,
		Annotations: map[string]string{config.RawResolutionAnnotation: config.RawResolutionValue},
		Spec:        cooprometheusv1alpha1.ScrapeConfigSpec{Params: map[string][]string{"match[]": {`{__name__=~"up"`}}},
	}
	caSecret := &corev1.Secret{Name: config.HubCASecretName, Namespace: config.HubInstallNamespace, Data: map[string][]byte{"ca.crt": []byte("ca")}}
	certSecret := &corev1.Secret{Name: config.ClientCertSecretName, Namespace: config.HubInstallNamespace, Data: map[string][]byte{"tls.crt": []byte("c"), "tls.key": []byte("k")}}

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	o := &OptionsBuilder{Logger: logr.Discard(), Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(caSecret, certSecret).Build()}
	var secrets []*corev1.Secret
	filtered, _, _, err := o.processScrapeConfigs(context.Background(), []*cooprometheusv1alpha1.ScrapeConfig{sc}, &cooprometheusv1alpha1.PrometheusAgent{}, "ca", "cert", &secrets, true, "openshift-monitoring", nil)
	require.NoError(t, err)
	require.Len(t, filtered, 1)
	assert.Equal(t, "bad", filtered[0].Name)
}
