package certrotationcontroller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/clock"

	"github.com/openshift/library-go/pkg/controller/factory"
	"github.com/openshift/library-go/pkg/operator/events"
)

func boolPtr(b bool) *bool { return &b }

func apiServerPod(name, hostIP string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "openshift-kube-apiserver",
			Labels:    map[string]string{"app": "openshift-kube-apiserver"},
		},
		Status: corev1.PodStatus{HostIP: hostIP},
	}
}

func kubernetesEndpointSlice(name string, endpoints []discoveryv1.Endpoint) *discoveryv1.EndpointSlice {
	return &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "default",
			Labels:    map[string]string{discoveryv1.LabelServiceName: "kubernetes"},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   endpoints,
	}
}

func TestIsPastBootstrapNode(t *testing.T) {
	tests := []struct {
		name                     string
		objects                  []runtime.Object
		alreadyConfirmed         bool
		expectErr                bool
		expectUnexpectedAddrsErr bool
		expectConfirmed          bool
	}{
		{
			name:             "already confirmed short-circuits",
			alreadyConfirmed: true,
			expectConfirmed:  true,
		},
		{
			name: "all endpoint addresses are known apiserver nodes",
			objects: []runtime.Object{
				apiServerPod("kube-apiserver-a", "10.0.0.1"),
				apiServerPod("kube-apiserver-b", "10.0.0.2"),
				kubernetesEndpointSlice("kubernetes-abc", []discoveryv1.Endpoint{
					{Addresses: []string{"10.0.0.1"}, Conditions: discoveryv1.EndpointConditions{Ready: boolPtr(true)}},
					{Addresses: []string{"10.0.0.2"}, Conditions: discoveryv1.EndpointConditions{Ready: boolPtr(true)}},
				}),
			},
			expectConfirmed: true,
		},
		{
			name: "unexpected ready address (bootstrap still present) returns unexpectedAddressesError",
			objects: []runtime.Object{
				apiServerPod("kube-apiserver-a", "10.0.0.1"),
				kubernetesEndpointSlice("kubernetes-abc", []discoveryv1.Endpoint{
					{Addresses: []string{"10.0.0.1"}, Conditions: discoveryv1.EndpointConditions{Ready: boolPtr(true)}},
					{Addresses: []string{"10.0.0.99"}, Conditions: discoveryv1.EndpointConditions{Ready: boolPtr(true)}},
				}),
			},
			expectErr:                true,
			expectUnexpectedAddrsErr: true,
		},
		{
			name: "unexpected but not-ready address is ignored",
			objects: []runtime.Object{
				apiServerPod("kube-apiserver-a", "10.0.0.1"),
				kubernetesEndpointSlice("kubernetes-abc", []discoveryv1.Endpoint{
					{Addresses: []string{"10.0.0.1"}, Conditions: discoveryv1.EndpointConditions{Ready: boolPtr(true)}},
					{Addresses: []string{"10.0.0.99"}, Conditions: discoveryv1.EndpointConditions{Ready: boolPtr(false)}},
				}),
			},
			expectConfirmed: true,
		},
		{
			name: "nil Ready is treated as ready",
			objects: []runtime.Object{
				apiServerPod("kube-apiserver-a", "10.0.0.1"),
				kubernetesEndpointSlice("kubernetes-abc", []discoveryv1.Endpoint{
					{Addresses: []string{"10.0.0.1"}},
				}),
			},
			expectConfirmed: true,
		},
		{
			name: "dual-stack slices are aggregated",
			objects: []runtime.Object{
				apiServerPod("kube-apiserver-a", "10.0.0.1"),
				kubernetesEndpointSlice("kubernetes-ipv4", []discoveryv1.Endpoint{
					{Addresses: []string{"10.0.0.1"}, Conditions: discoveryv1.EndpointConditions{Ready: boolPtr(true)}},
				}),
				func() *discoveryv1.EndpointSlice {
					s := kubernetesEndpointSlice("kubernetes-ipv6", []discoveryv1.Endpoint{
						{Addresses: []string{"fd00::99"}, Conditions: discoveryv1.EndpointConditions{Ready: boolPtr(true)}},
					})
					s.AddressType = discoveryv1.AddressTypeIPv6
					return s
				}(),
			},
			// fd00::99 is not a known node IP -> unexpected
			expectErr:                true,
			expectUnexpectedAddrsErr: true,
		},
		{
			name: "no endpointslices returns stuck error",
			objects: []runtime.Object{
				apiServerPod("kube-apiserver-a", "10.0.0.1"),
			},
			expectErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			kubeClient := fake.NewSimpleClientset(tc.objects...)
			c := &SATokenSignerController{
				podClient:                  kubeClient.CoreV1(),
				endpointSliceClient:        kubeClient.DiscoveryV1(),
				confirmedBootstrapNodeGone: tc.alreadyConfirmed,
			}
			recorder := events.NewInMemoryRecorder("test", clock.RealClock{})
			syncCtx := factory.NewSyncContext("test", recorder)

			err := c.isPastBootstrapNode(context.TODO(), syncCtx)

			if tc.expectErr && err == nil {
				t.Fatalf("expected an error, got nil")
			}
			if !tc.expectErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.expectUnexpectedAddrsErr && !isUnexpectedAddressesError(err) {
				t.Fatalf("expected unexpectedAddressesError, got %v", err)
			}
			if c.confirmedBootstrapNodeGone != tc.expectConfirmed {
				t.Fatalf("confirmedBootstrapNodeGone = %v, want %v", c.confirmedBootstrapNodeGone, tc.expectConfirmed)
			}
		})
	}
}
