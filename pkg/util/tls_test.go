// Copyright (c) Red Hat, Inc.
// Copyright Contributors to the Open Cluster Management project
// Licensed under the Apache License 2.0

package util

import (
	"context"
	"crypto/tls"
	"testing"

	configv1 "github.com/openshift/api/config/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newTestScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	_ = configv1.AddToScheme(s)
	return s
}

func newAPIServerWithProfile(profile *configv1.TLSSecurityProfile, adherence configv1.TLSAdherencePolicy) *configv1.APIServer {
	return &configv1.APIServer{
		Name: "cluster",
		Spec: configv1.APIServerSpec{
			TLSSecurityProfile: profile,
			TLSAdherence:       adherence,
		},
	}
}

func setFakeClient(objs ...client.Object) {
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(objs...).Build()
	tlsClientFunc = func() (client.Client, error) {
		return c, nil
	}
}

func TestGetOrCreateTLSProfileSpec(t *testing.T) {
	strict := configv1.TLSAdherencePolicyStrictAllComponents
	intermediateSpec := configv1.TLSProfiles[configv1.TLSProfileIntermediateType]

	tests := []struct {
		name       string
		profile    *configv1.TLSSecurityProfile
		adherence  configv1.TLSAdherencePolicy
		wantedSpec *configv1.TLSProfileSpec
	}{
		{
			name: "strict + intermediate profile",
			profile: &configv1.TLSSecurityProfile{
				Type: configv1.TLSProfileIntermediateType,
			},
			adherence:  strict,
			wantedSpec: configv1.TLSProfiles[configv1.TLSProfileIntermediateType],
		},
		{
			name: "strict + modern profile",
			profile: &configv1.TLSSecurityProfile{
				Type: configv1.TLSProfileModernType,
			},
			adherence:  strict,
			wantedSpec: configv1.TLSProfiles[configv1.TLSProfileModernType],
		},
		{
			name: "strict + old profile",
			profile: &configv1.TLSSecurityProfile{
				Type: configv1.TLSProfileOldType,
			},
			adherence:  strict,
			wantedSpec: configv1.TLSProfiles[configv1.TLSProfileOldType],
		},
		{
			name:       "strict + nil profile defaults to intermediate",
			profile:    nil,
			adherence:  strict,
			wantedSpec: intermediateSpec,
		},
		{
			name: "NoOpinion adherence defaults to intermediate",
			profile: &configv1.TLSSecurityProfile{
				Type: configv1.TLSProfileModernType,
			},
			adherence:  configv1.TLSAdherencePolicyNoOpinion,
			wantedSpec: intermediateSpec,
		},
		{
			name: "empty adherence defaults to intermediate",
			profile: &configv1.TLSSecurityProfile{
				Type: configv1.TLSProfileModernType,
			},
			adherence:  "",
			wantedSpec: intermediateSpec,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer resetTLSState()
			setFakeClient(newAPIServerWithProfile(tt.profile, tt.adherence))

			spec, err := GetOrCreateTLSProfileSpec(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tt.wantedSpec.MinTLSVersion, spec.MinTLSVersion)
		})
	}
}

func TestGetOrCreateTLSProfileSpec_NotFound(t *testing.T) {
	defer resetTLSState()
	// No APIServer object
	setFakeClient()

	spec, err := GetOrCreateTLSProfileSpec(context.Background())
	require.NoError(t, err)

	intermediateSpec := configv1.TLSProfiles[configv1.TLSProfileIntermediateType]
	assert.Equal(t, intermediateSpec.MinTLSVersion, spec.MinTLSVersion)
}

func TestGetOrCreateTLSProfileSpec_Caching(t *testing.T) {
	defer resetTLSState()

	setFakeClient(newAPIServerWithProfile(&configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileModernType,
	}, configv1.TLSAdherencePolicyStrictAllComponents))

	spec1, err := GetOrCreateTLSProfileSpec(context.Background())
	require.NoError(t, err)

	// Break the client and verify the second still returns cached value
	tlsClientFunc = func() (client.Client, error) {
		return nil, assert.AnError
	}

	spec2, err := GetOrCreateTLSProfileSpec(context.Background())
	require.NoError(t, err)
	assert.Equal(t, spec1, spec2)
}

func TestGetOrCreateTLSConfig(t *testing.T) {
	tests := []struct {
		name           string
		profile        *configv1.TLSSecurityProfile
		adherence      configv1.TLSAdherencePolicy
		wantMinVersion uint16
	}{
		{
			name: "strict + intermediate",
			profile: &configv1.TLSSecurityProfile{
				Type: configv1.TLSProfileIntermediateType,
			},
			adherence:      configv1.TLSAdherencePolicyStrictAllComponents,
			wantMinVersion: tls.VersionTLS12,
		},
		{
			name: "strict + modern",
			profile: &configv1.TLSSecurityProfile{
				Type: configv1.TLSProfileModernType,
			},
			adherence:      configv1.TLSAdherencePolicyStrictAllComponents,
			wantMinVersion: tls.VersionTLS13,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer resetTLSState()
			setFakeClient(newAPIServerWithProfile(tt.profile, tt.adherence))

			tlsConfigFn, err := GetOrCreateTLSConfig(context.Background())
			require.NoError(t, err)

			cfg := &tls.Config{}
			tlsConfigFn(cfg)
			assert.Equal(t, tt.wantMinVersion, cfg.MinVersion)
		})
	}
}

func TestGetTLSVersionAndCiphers(t *testing.T) {
	defer resetTLSState()

	setFakeClient(newAPIServerWithProfile(&configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileIntermediateType,
	}, configv1.TLSAdherencePolicyStrictAllComponents))

	minVer, ciphers, err := GetTLSVersionAndCiphers(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "VersionTLS12", minVer)
	assert.NotEmpty(t, ciphers)
	assert.Contains(t, ciphers, "TLS_")
}

func TestSetTLSSecurityConfiguration(t *testing.T) {
	defer resetTLSState()

	setFakeClient(newAPIServerWithProfile(&configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileIntermediateType,
	}, configv1.TLSAdherencePolicyStrictAllComponents))

	args := []string{"--upstream=http://127.0.0.1:9090"}
	args, err := SetTLSSecurityConfiguration(context.Background(), args, "--tls-cipher-suites=", "--tls-min-version=")
	require.NoError(t, err)

	var hasCiphers, hasVersion bool
	for _, arg := range args {
		if len(arg) > len("--tls-cipher-suites=") && arg[:len("--tls-cipher-suites=")] == "--tls-cipher-suites=" {
			hasCiphers = true
		}
		if len(arg) > len("--tls-min-version=") && arg[:len("--tls-min-version=")] == "--tls-min-version=" {
			hasVersion = true
		}
	}
	assert.True(t, hasCiphers, "expected --tls-cipher-suites arg")
	assert.True(t, hasVersion, "expected --tls-min-version arg")
}

func TestSetTLSSecurityConfiguration_OverwriteExisting(t *testing.T) {
	defer resetTLSState()

	setFakeClient(newAPIServerWithProfile(&configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileModernType,
	}, configv1.TLSAdherencePolicyStrictAllComponents))

	args := []string{
		"--upstream=http://127.0.0.1:9090",
		"--tls-min-version=VersionTLS10",
		"--tls-cipher-suites=OLD_CIPHER",
	}
	args, err := SetTLSSecurityConfiguration(context.Background(), args, "--tls-cipher-suites=", "--tls-min-version=")
	require.NoError(t, err)

	// Should have overwritten, not duplicated
	var versionCount int
	for _, arg := range args {
		if len(arg) > len("--tls-min-version=") && arg[:len("--tls-min-version=")] == "--tls-min-version=" {
			versionCount++
		}
	}
	assert.Equal(t, 1, versionCount, "should overwrite not duplicate --tls-min-version")
}

func TestTLSGroupsToCurvePreferences(t *testing.T) {
	tests := []struct {
		name   string
		groups string
		want   string
	}{
		{name: "empty", groups: "", want: ""},
		{name: "single group", groups: "X25519", want: "29"},
		{name: "multiple groups", groups: "X25519,secp256r1,secp384r1,secp521r1", want: "29,23,24,25"},
		{name: "ML-KEM hybrid groups", groups: "X25519MLKEM768,SecP256r1MLKEM768,SecP384r1MLKEM1024", want: "4588,4587,4589"},
		{name: "unknown groups are skipped", groups: "X25519,not-a-group,secp384r1", want: "29,24"},
		{name: "only unknown groups", groups: "foo,bar", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, TLSGroupsToCurvePreferences(tt.groups))
		})
	}
}

func TestFetchTLSAdherencePolicy(t *testing.T) {
	tests := []struct {
		name       string
		adherence  configv1.TLSAdherencePolicy
		wantPolicy configv1.TLSAdherencePolicy
	}{
		{
			name:       "returns StrictAllComponents when set",
			adherence:  configv1.TLSAdherencePolicyStrictAllComponents,
			wantPolicy: configv1.TLSAdherencePolicyStrictAllComponents,
		},
		{
			name:       "returns LegacyAdheringComponentsOnly when set",
			adherence:  configv1.TLSAdherencePolicyLegacyAdheringComponentsOnly,
			wantPolicy: configv1.TLSAdherencePolicyLegacyAdheringComponentsOnly,
		},
		{
			name:       "returns NoOpinion (empty) when unset",
			adherence:  configv1.TLSAdherencePolicyNoOpinion,
			wantPolicy: configv1.TLSAdherencePolicyNoOpinion,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer resetTLSState()
			setFakeClient(newAPIServerWithProfile(nil, tt.adherence))

			policy, err := FetchTLSAdherencePolicy(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tt.wantPolicy, policy)
		})
	}
}

func TestFetchTLSAdherencePolicy_NotFound(t *testing.T) {
	defer resetTLSState()
	// No APIServer object — should return NoOpinion without error
	setFakeClient()

	policy, err := FetchTLSAdherencePolicy(context.Background())
	// FetchAPIServerTLSAdherencePolicy returns an error when the resource is not found
	require.Error(t, err)
	assert.Equal(t, configv1.TLSAdherencePolicyNoOpinion, policy)
}

func TestShouldRestartOnTLSProfileChange(t *testing.T) {
	tests := []struct {
		name        string
		policy      configv1.TLSAdherencePolicy
		wantRestart bool
	}{
		{
			name:        "NoOpinion (empty) — should NOT restart",
			policy:      configv1.TLSAdherencePolicyNoOpinion,
			wantRestart: false,
		},
		{
			name:        "LegacyAdheringComponentsOnly — should NOT restart",
			policy:      configv1.TLSAdherencePolicyLegacyAdheringComponentsOnly,
			wantRestart: false,
		},
		{
			name:        "StrictAllComponents — should restart",
			policy:      configv1.TLSAdherencePolicyStrictAllComponents,
			wantRestart: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ShouldRestartOnTLSProfileChange(tt.policy)
			assert.Equal(t, tt.wantRestart, got,
				"ShouldRestartOnTLSProfileChange(%q) = %v, want %v",
				tt.policy, got, tt.wantRestart)
		})
	}
}

func resetTLSState() {
	tlsProfileSpec = nil
	tlsConfig = nil
	ocpConfigClient = nil
	tlsClientFunc = func() (client.Client, error) {
		return getOrCreateOCPConfigCRClient()
	}
}
