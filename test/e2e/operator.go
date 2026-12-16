package e2e

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	g "github.com/onsi/ginkgo/v2"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	machineryerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apiserver/pkg/storage/names"
	"k8s.io/client-go/kubernetes"
	policyclientv1 "k8s.io/client-go/kubernetes/typed/policy/v1"
	"k8s.io/utils/ptr"

	operatorv1client "github.com/openshift/client-go/operator/clientset/versioned/typed/operator/v1"
	routeclient "github.com/openshift/client-go/route/clientset/versioned"
	"github.com/openshift/cluster-kube-controller-manager-operator/pkg/operator/operatorclient"
	testlib "github.com/openshift/cluster-kube-controller-manager-operator/test/library"
	"github.com/openshift/library-go/test/library/metrics"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"
)

var _ = g.Describe("kube-controller-manager-operator", func() {
	g.It("TestOperatorNamespace", func() {
		testOperatorNamespace(g.GinkgoTB())
	})

	// TestPodDisruptionBudgetAtLimitAlert tests that PodDisruptionBudgetAtLimit alert behaves properly
	g.Context("TestPodDisruptionBudgetAtLimitAlert [Serial]", func() {
		tests := []struct {
			name           string
			createPod      bool
			shouldAlert    bool
			minAvailable   int
			maxUnavailable int
		}{
			// test PodDisruptionBudgetAtLimit alert exists when there is a pdb at limit
			// See https://bugzilla.redhat.com/show_bug.cgi?id=1762888
			{
				name:         "should alert when pdb at limit",
				createPod:    true,
				shouldAlert:  true,
				minAvailable: 1,
			},
			// test PodDisruptionBudgetAtLimit alert missing when no app exists (currentHealthy and desiredHealthy equal to 0)
			// See https://bugzilla.redhat.com/show_bug.cgi?id=2053622
			{
				name:           "should not alert when pdb at limit but no app pods exist",
				createPod:      false,
				shouldAlert:    false,
				maxUnavailable: 1,
			},
		}
		for _, test := range tests {
			test := test
			g.It(test.name, func() {
				testPodDisruptionBudgetAtLimitAlert(g.GinkgoTB(), test.createPod, test.shouldAlert, test.minAvailable, test.maxUnavailable)
			})
		}
	})

	// This test deletes everything managed by the target config controller and expects it to be recreated
	g.Context("TestTargetConfigController [Serial][Disruptive]", func() {
		tests := []struct {
			name         string
			resourceName string
			namespace    string
		}{
			{
				name:         "KCM config",
				resourceName: "config",
				namespace:    operatorclient.TargetNamespace,
			},
			{
				name:         "cluster policy controller config",
				resourceName: "cluster-policy-controller-config",
				namespace:    operatorclient.TargetNamespace,
			},
			{
				name:         "csr-signer-ca",
				resourceName: "csr-signer-ca",
				namespace:    operatorclient.OperatorNamespace,
			},
		}
		for _, test := range tests {
			test := test
			g.It(test.name, func() {
				testConfigMapDeletionCase(g.GinkgoTB(), test.namespace, test.resourceName)
			})
		}
	})

	// This test deletes everything managed by the resource sync controller and expects it to be recreated
	g.Context("TestResourceSyncController [Serial][Disruptive]", func() {
		tests := []struct {
			name         string
			resourceName string
			namespace    string
		}{
			{
				name:         "csr-controller-ca",
				resourceName: "csr-controller-ca",
				namespace:    operatorclient.OperatorNamespace,
			},
			{
				name:         "service-ca",
				resourceName: "service-ca",
				namespace:    operatorclient.TargetNamespace,
			},
			{
				name:         "client-ca",
				resourceName: "client-ca",
				namespace:    operatorclient.TargetNamespace,
			},
			{
				name:         "aggregator-client-ca",
				resourceName: "aggregator-client-ca",
				namespace:    operatorclient.TargetNamespace,
			},
		}
		for _, test := range tests {
			test := test
			g.It(test.name, func() {
				testConfigMapDeletionCase(g.GinkgoTB(), test.namespace, test.resourceName)
			})
		}
	})

	// This test verifies that KCM can recover from having its lease deleted
	// See https://bugzilla.redhat.com/show_bug.cgi?id=1744984
	g.Context("TestKCMLeaseRecovery", func() {
		tests := []struct {
			name      string
			namespace string
			leaseName string
		}{
			{
				name:      "kube-controller-manager",
				namespace: "kube-system",
				leaseName: "kube-controller-manager",
			},
			{
				name:      "cert-recovery-controller-lock",
				namespace: operatorclient.TargetNamespace,
				leaseName: "cert-recovery-controller-lock",
			},
			{
				name:      "cluster-policy-controller-lock",
				namespace: operatorclient.TargetNamespace,
				leaseName: "cluster-policy-controller-lock",
			},
		}
		for _, test := range tests {
			test := test
			g.It(test.name, func() {
				testKCMLeaseRecovery(g.GinkgoTB(), test.namespace, test.leaseName)
			})
		}
	})

	g.It("TestLogLevel [Serial]", func() {
		testLogLevel(g.GinkgoTB())
	})
})

func testOperatorNamespace(t testing.TB) {
	kubeConfig, err := testlib.NewClientConfigForTest()
	if err != nil {
		t.Fatal(err)
	}
	kubeClient, err := kubernetes.NewForConfig(kubeConfig)
	if err != nil {
		t.Fatal(err)
	}

	_, err = kubeClient.CoreV1().Namespaces().Get(context.Background(), operatorclient.OperatorNamespace, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
}

func testPodDisruptionBudgetAtLimitAlert(t testing.TB, createPod, shouldAlert bool, minAvailable, maxUnavailable int) {
	kubeConfig, err := testlib.NewClientConfigForTest()
	if err != nil {
		t.Fatal(err)
	}

	kubeClient, err := kubernetes.NewForConfig(kubeConfig)
	if err != nil {
		t.Fatal(err)
	}

	routeClient, err := routeclient.NewForConfig(kubeConfig)
	if err != nil {
		t.Fatal(err)
	}

	policyClient, err := policyclientv1.NewForConfig(kubeConfig)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	// Warning: when shouldAlert is false, the test waits for this whole duration
	testTimeout := time.Second * 120

	name := names.SimpleNameGenerator.GenerateName("pdbtest-")
	_, err = kubeClient.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
	},
		metav1.CreateOptions{},
	)
	if err != nil {
		t.Fatalf("could not create test namespace: %v", err)
	}
	defer kubeClient.CoreV1().Namespaces().Delete(ctx, name, metav1.DeleteOptions{})
	err = testlib.WaitForServiceAccountInNamespace(kubeClient, name, "default")
	if err != nil {
		t.Fatal(err)
	}

	labels := map[string]string{"app": "pdbtest"}
	err = pdbCreate(policyClient, name, minAvailable, maxUnavailable, labels)
	if err != nil {
		t.Fatal(err)
	}

	err = wait.PollImmediate(time.Second*1, testTimeout, func() (bool, error) {
		pdb, err := policyClient.PodDisruptionBudgets(name).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, fmt.Errorf("waiting for poddisruptionbudget: %w", err)
		}
		// Confirm the PDB is being reconciled by checking ObservedGeneration
		if pdb.Status.ObservedGeneration == 0 {
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if createPod {
		err = podCreate(kubeClient, name, labels)
		if err != nil {
			t.Fatal(err)
		}
		var pods *corev1.PodList
		// Poll to confirm pod is running
		wait.PollImmediate(time.Second*1, testTimeout, func() (bool, error) {
			pods, err = kubeClient.CoreV1().Pods(name).List(ctx, metav1.ListOptions{LabelSelector: "app=pdbtest"})
			if err != nil {
				return false, err
			}
			if len(pods.Items) > 0 && pods.Items[0].Status.Phase == corev1.PodRunning {
				return true, nil
			}
			return false, nil
		})
	}

	// Now check for alert
	prometheusClient, err := metrics.NewPrometheusClient(ctx, kubeClient, routeClient)
	if err != nil {
		t.Fatalf("error creating route client for prometheus: %v", err)
	}
	var response model.Value
	// Note: prometheus/client_golang Alerts method only works with the deprecated prometheus-k8s route.
	// Our helper uses the thanos-querier route.  Because of this, have to pass the entire alert as a query.
	// The thanos behavior is to error on partial response.
	query := fmt.Sprintf("ALERTS{alertname=\"PodDisruptionBudgetAtLimit\",alertstate=\"pending\",namespace=\"%s\",poddisruptionbudget=\"%s\",prometheus=\"openshift-monitoring/k8s\",severity=\"warning\"}==1", name, name)
	err = wait.PollImmediate(time.Second*3, testTimeout, func() (bool, error) {
		response, _, _, err = prometheusClient.Query(context.Background(), query, time.Now())
		if err != nil {
			return false, fmt.Errorf("error querying prometheus: %v", err)
		}
		if len(response.String()) == 0 {
			return false, nil
		}
		return true, nil
	})
	if shouldAlert {
		if err != nil {
			t.Fatalf("error querying prometheus: %v", err)
		}
	} else {
		if !errors.Is(err, wait.ErrWaitTimeout) {
			t.Fatalf("expected timeout err as alert should not be received, got: %v", err)
		}
	}
}

func testConfigMapDeletionCase(t testing.TB, namespace, resourceName string) {
	kubeConfig, err := testlib.NewClientConfigForTest()
	if err != nil {
		t.Fatal(err)
	}
	kubeClient, err := kubernetes.NewForConfig(kubeConfig)
	if err != nil {
		t.Fatal(err)
	}

	err = testConfigMapDeletion(kubeClient, namespace, resourceName)
	if err != nil {
		t.Errorf("error waiting for creation of %s: %+v", resourceName, err)
	}
}

func testConfigMapDeletion(kubeClient *kubernetes.Clientset, namespace, config string) error {
	ctx := context.Background()
	err := kubeClient.CoreV1().ConfigMaps(namespace).Delete(ctx, config, metav1.DeleteOptions{})
	if err != nil {
		return err
	}
	err = wait.Poll(time.Second*5, time.Second*120, func() (bool, error) {
		_, err := kubeClient.CoreV1().ConfigMaps(namespace).Get(ctx, config, metav1.GetOptions{})
		if machineryerrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, nil
	})
	return err
}

func testKCMLeaseRecovery(t testing.TB, namespace, leaseName string) {
	kubeConfig, err := testlib.NewClientConfigForTest()
	if err != nil {
		t.Fatal(err)
	}
	kubeClient, err := kubernetes.NewForConfig(kubeConfig)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	// Try to delete the lease object
	err = kubeClient.CoordinationV1().Leases(namespace).Delete(ctx, leaseName, metav1.DeleteOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// Check to see that the lease object then gets recreated
	err = wait.Poll(time.Second*5, time.Second*300, func() (bool, error) {
		_, err := kubeClient.CoordinationV1().Leases(namespace).Get(ctx, leaseName, metav1.GetOptions{})
		if machineryerrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func testLogLevel(t testing.TB) {
	kubeConfig, err := testlib.NewClientConfigForTest()
	require.NoError(t, err)
	kubeClient, err := kubernetes.NewForConfig(kubeConfig)
	require.NoError(t, err)
	operatorClientSet, err := operatorv1client.NewForConfig(kubeConfig)
	require.NoError(t, err)
	kcmOperator := operatorClientSet.KubeControllerManagers()
	kcmOperatorConfig, err := kcmOperator.Get(context.TODO(), "cluster", metav1.GetOptions{})
	require.NoError(t, err)

	kcmOperatorConfig.Spec.LogLevel = "Debug"
	kcmOperator.Update(context.TODO(), kcmOperatorConfig, metav1.UpdateOptions{})
	require.NoError(t, err)

	// wait for KCM pods to be successfully running
	// then check that "v=4" was added to the appropriate containers
	var lastListErr error
	err = wait.PollImmediate(1*time.Second, 10*time.Minute, func() (bool, error) {
		var pods *corev1.PodList
		pods, lastListErr = kubeClient.CoreV1().Pods(operatorclient.TargetNamespace).List(context.TODO(), metav1.ListOptions{LabelSelector: "app=kube-controller-manager"})
		if lastListErr != nil {
			return false, nil
		}
		for _, pod := range pods.Items {
			if pod.Status.Phase != corev1.PodRunning {
				return false, nil
			}
			for _, container := range pod.Spec.Containers {
				if container.Name == "kube-controller-manager-cert-syncer" {
					continue
				}
				if !strings.Contains(container.Args[0], "v=4") {
					return false, nil
				}
			}
		}
		return true, nil
	})
	require.NoError(t, lastListErr)
	require.NoError(t, err)
}

func pdbCreate(client *policyclientv1.PolicyV1Client, name string, minAvailable int, maxUnavailable int, labels map[string]string) error {
	pdb := &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Spec: policyv1.PodDisruptionBudgetSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
		},
	}
	if minAvailable > 0 {
		minA := intstr.FromInt(minAvailable)
		pdb.Spec.MinAvailable = &minA
	}
	if maxUnavailable > 0 {
		maxU := intstr.FromInt(maxUnavailable)
		pdb.Spec.MaxUnavailable = &maxU
	}
	_, err := client.PodDisruptionBudgets(name).Create(context.Background(), pdb, metav1.CreateOptions{})
	return err
}

func podCreate(client *kubernetes.Clientset, name string, labels map[string]string) error {
	runAsNonRoot := true
	allowPrivilegeEscalation := false
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: name,
			Labels:    labels,
		},
		Spec: corev1.PodSpec{
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: &runAsNonRoot,
				SeccompProfile: &corev1.SeccompProfile{
					Type: corev1.SeccompProfileTypeRuntimeDefault,
				},
			},
			Containers: []corev1.Container{
				{
					Name:  "test",
					Image: "centos:7",
					Command: []string{
						"sh",
						"-c",
						"trap exit TERM; while true; do sleep 5; done",
					},
					SecurityContext: &corev1.SecurityContext{
						AllowPrivilegeEscalation: &allowPrivilegeEscalation,
						Capabilities: &corev1.Capabilities{
							Drop: []corev1.Capability{
								"ALL",
							},
						},
						ReadOnlyRootFilesystem: ptr.To(true),
					},
				},
			},
		},
	}
	_, err := client.CoreV1().Pods(name).Create(context.Background(), pod, metav1.CreateOptions{})
	return err
}
