package remotewrite

import (
	"testing"

	cooprometheusv1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1"
	cooprometheusv1alpha1 "github.com/rhobs/obo-prometheus-operator/pkg/apis/monitoring/v1alpha1"
	"github.com/stolostron/multicluster-observability-addon/internal/metrics/validation"
	"github.com/stretchr/testify/assert"
	"k8s.io/utils/ptr"
)

// The selectors skipped by MCOA when rendering raw scrape configs must be exactly the ones reported
// as invalid on the hub resource.
func TestSelectorValidationConsistency(t *testing.T) {
	agent := &cooprometheusv1alpha1.PrometheusAgent{
		Spec: cooprometheusv1alpha1.PrometheusAgentSpec{CommonPrometheusFields: cooprometheusv1.CommonPrometheusFields{
			RemoteWrite: []cooprometheusv1.RemoteWriteSpec{{Name: ptr.To("acm-observability"), URL: "https://hub.example.com"}},
		}},
	}
	for _, selector := range []string{
		`up`,
		`{__name__="up"}`,
		`{__name__=~"node_.*", job!="x"}`,
		`{__name__=~"up"`,
		`up{`,
		`sum(up)`,
		`{}`,
		`{job=~".*"}`,
	} {
		t.Run(selector, func(t *testing.T) {
			sc := &cooprometheusv1alpha1.ScrapeConfig{Spec: cooprometheusv1alpha1.ScrapeConfigSpec{Params: map[string][]string{"match[]": {selector}}}}

			_, transpileErr := Transpile(sc, agent)
			validateErr := ValidateSelectors(sc)
			reported := false
			for _, issue := range validation.ValidateScrapeConfigSpec(&sc.Spec).Issues {
				reported = reported || issue.Reason == "InvalidMetricSelector"
			}

			assert.Equal(t, transpileErr != nil, validateErr != nil, "Transpile and ValidateSelectors disagree")
			assert.Equal(t, transpileErr != nil, reported, "Transpile and the hub validation disagree")
		})
	}
}
