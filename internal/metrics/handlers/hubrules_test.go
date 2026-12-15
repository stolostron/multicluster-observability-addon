package handlers

import (
	"context"
	"errors"
	"testing"

	"github.com/go-logr/logr"
	prometheusv1 "github.com/prometheus-operator/prometheus-operator/pkg/apis/monitoring/v1"
	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

var errRBAC = errors.New("rbac")

func TestDropRulesEvaluatedByHubPlatformPrometheus(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)

	monitored := &corev1.Namespace{Name: "monitored", Labels: map[string]string{clusterMonitoringLabel: "true"}}
	unmonitored := &corev1.Namespace{Name: "unmonitored"}
	rule := func(ns, name string) *prometheusv1.PrometheusRule {
		return &prometheusv1.PrometheusRule{Namespace: ns, Name: name}
	}
	names := func(rules []*prometheusv1.PrometheusRule) []string {
		var ret []string
		for _, r := range rules {
			ret = append(ret, r.Namespace+"/"+r.Name)
		}
		return ret
	}

	t.Run("drops rules of namespaces loaded by the platform Prometheus", func(t *testing.T) {
		o := &OptionsBuilder{
			Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(monitored, unmonitored).Build(),
			Logger: logr.Discard(),
		}
		rules := []*prometheusv1.PrometheusRule{
			rule("monitored", "a"),
			rule("unmonitored", "b"),
			rule("monitored", "c"),
			rule("missing", "d"),
		}
		assert.Equal(t, []string{"unmonitored/b", "missing/d"}, names(o.dropRulesEvaluatedByHubPlatformPrometheus(context.Background(), rules)))
	})

	t.Run("keeps the rules when the namespace cannot be read", func(t *testing.T) {
		o := &OptionsBuilder{
			Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(monitored).WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					return apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, key.Name, errRBAC)
				},
			}).Build(),
			Logger: logr.Discard(),
		}
		rules := []*prometheusv1.PrometheusRule{rule("monitored", "a")}
		assert.Equal(t, []string{"monitored/a"}, names(o.dropRulesEvaluatedByHubPlatformPrometheus(context.Background(), rules)))
	})
}
