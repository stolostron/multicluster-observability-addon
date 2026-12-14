package etcd

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildETCDOverview(t *testing.T) {
	builder, err := BuildETCDOverview("test-project", "test-datasource", "test-cluster-label")
	require.NoError(t, err)

	require.Equal(t, "k8s-etcd", builder.Dashboard.Metadata.Name)
	require.Equal(t, "test-project", builder.Dashboard.Metadata.Project)
	require.Equal(t, "Kubernetes / etcd Cluster", builder.Dashboard.Spec.Display.Name)
}
