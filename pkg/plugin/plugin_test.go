package plugin

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/internal/defaults"
	"github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/internal/utils"
	"github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/pkg/mocks"
	"github.com/argoproj/argo-rollouts/pkg/apis/rollouts/v1alpha1"
	rolloutsPlugin "github.com/argoproj/argo-rollouts/rollout/trafficrouting/plugin/rpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	log "github.com/sirupsen/logrus"
	gwFake "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned/fake"

	goPlugin "github.com/hashicorp/go-plugin"
)

var testHandshake = goPlugin.HandshakeConfig{
	ProtocolVersion:  1,
	MagicCookieKey:   "ARGO_ROLLOUTS_RPC_PLUGIN",
	MagicCookieValue: "trafficrouter",
}

func TestRunSuccessfully(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(&mocks.HTTPRouteObj, &mocks.GRPCRouteObj, &mocks.TCPPRouteObj, &mocks.TLSRouteObj),
	}

	// pluginMap is the map of plugins we can dispense.
	var pluginMap = map[string]goPlugin.Plugin{
		"RpcTrafficRouterPlugin": &rolloutsPlugin.RpcTrafficRouterPlugin{Impl: rpcPluginImp},
	}

	ch := make(chan *goPlugin.ReattachConfig, 1)
	closeCh := make(chan struct{})
	go goPlugin.Serve(&goPlugin.ServeConfig{
		HandshakeConfig: testHandshake,
		Plugins:         pluginMap,
		Test: &goPlugin.ServeTestConfig{
			Context:          ctx,
			ReattachConfigCh: ch,
			CloseCh:          closeCh,
		},
	})

	// We should get a config
	var config *goPlugin.ReattachConfig
	select {
	case config = <-ch:
	case <-time.After(2000 * time.Millisecond):
		t.Fatal("should've received reattach")
	}
	if config == nil {
		t.Fatal("config should not be nil")
	}

	// Connect!
	c := goPlugin.NewClient(&goPlugin.ClientConfig{
		Cmd:             nil,
		HandshakeConfig: testHandshake,
		Plugins:         pluginMap,
		Reattach:        config,
	})
	client, err := c.Client()
	if err != nil {
		t.Fatalf("err: %s", err)
	}

	// Pinging should work
	if err := client.Ping(); err != nil {
		t.Fatalf("should not err: %s", err)
	}

	// Kill which should do nothing
	c.Kill()
	if err := client.Ping(); err != nil {
		t.Fatalf("should not err: %s", err)
	}

	// Request the plugin
	raw, err := client.Dispense("RpcTrafficRouterPlugin")
	if err != nil {
		t.Fail()
	}

	pluginInstance := raw.(*rolloutsPlugin.TrafficRouterPluginRPC)
	t.Run("SetHTTPRouteWeight", func(t *testing.T) {
		var desiredWeight int32 = 30
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			HTTPRoute: mocks.HTTPRouteName,
		})
		err := pluginInstance.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})

		assert.Empty(t, err.Error())
		updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, 100-desiredWeight, *(updatedHTTP.Spec.Rules[0].BackendRefs[0].Weight))
		assert.Equal(t, desiredWeight, *(updatedHTTP.Spec.Rules[0].BackendRefs[1].Weight))
	})
	t.Run("SetWeightUsesMaxTrafficWeight", func(t *testing.T) {
		maxWeight := int32(100000)
		const desiredWeight = int32(20000)
		rpcPluginImp.GatewayAPIClientset = gwFake.NewSimpleClientset(&mocks.HTTPRouteObj, &mocks.GRPCRouteObj, &mocks.TCPPRouteObj, &mocks.TLSRouteObj)
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			HTTPRoute: mocks.HTTPRouteName,
			GRPCRoute: mocks.GRPCRouteName,
			TCPRoute:  mocks.TCPRouteName,
			TLSRoute:  mocks.TLSRouteName,
		})
		rollout.Spec.Strategy.Canary.TrafficRouting.MaxTrafficWeight = &maxWeight

		err := pluginInstance.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})

		assert.Empty(t, err.Error())
		updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, maxWeight-desiredWeight, *(updatedHTTP.Spec.Rules[0].BackendRefs[0].Weight))
		assert.Equal(t, desiredWeight, *(updatedHTTP.Spec.Rules[0].BackendRefs[1].Weight))
		updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, maxWeight-desiredWeight, *(updatedGRPC.Spec.Rules[0].BackendRefs[0].Weight))
		assert.Equal(t, desiredWeight, *(updatedGRPC.Spec.Rules[0].BackendRefs[1].Weight))
		updatedTCP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TCPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TCPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, maxWeight-desiredWeight, *(updatedTCP.Spec.Rules[0].BackendRefs[0].Weight))
		assert.Equal(t, desiredWeight, *(updatedTCP.Spec.Rules[0].BackendRefs[1].Weight))
		updatedTLS, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TLSRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TLSRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, maxWeight-desiredWeight, *(updatedTLS.Spec.Rules[0].BackendRefs[0].Weight))
		assert.Equal(t, desiredWeight, *(updatedTLS.Spec.Rules[0].BackendRefs[1].Weight))
	})
	t.Run("SetHTTPRouteWeightAddsAndRemovesLabel", func(t *testing.T) {
		httpRoute := mocks.CreateHTTPRouteWithLabels(mocks.HTTPRouteName, nil)
		rpcPluginImp.GatewayAPIClientset = gwFake.NewSimpleClientset(httpRoute, &mocks.GRPCRouteObj, &mocks.TCPPRouteObj, &mocks.TLSRouteObj)
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			HTTPRoute: mocks.HTTPRouteName,
		})

		err := pluginInstance.SetWeight(rollout, 25, []v1alpha1.WeightDestination{})
		assert.Empty(t, err.Error())
		updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, defaults.InProgressLabelValue, updatedHTTP.Labels[defaults.InProgressLabelKey])

		err = pluginInstance.SetWeight(rollout, 0, []v1alpha1.WeightDestination{})
		assert.Empty(t, err.Error())
		updatedHTTP, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		_, exists := updatedHTTP.Labels[defaults.InProgressLabelKey]
		assert.False(t, exists)
	})
	t.Run("SetGRPCRouteWeight", func(t *testing.T) {
		var desiredWeight int32 = 30
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			GRPCRoute: mocks.GRPCRouteName,
		})
		err := pluginInstance.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})

		assert.Empty(t, err.Error())
		updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, 100-desiredWeight, *(updatedGRPC.Spec.Rules[0].BackendRefs[0].Weight))
		assert.Equal(t, desiredWeight, *(updatedGRPC.Spec.Rules[0].BackendRefs[1].Weight))
	})
	t.Run("SetGRPCRouteWeightAddsAndRemovesLabel", func(t *testing.T) {
		grpcRoute := mocks.CreateGRPCRouteWithLabels(mocks.GRPCRouteName, nil)
		rpcPluginImp.GatewayAPIClientset = gwFake.NewSimpleClientset(&mocks.HTTPRouteObj, grpcRoute, &mocks.TCPPRouteObj, &mocks.TLSRouteObj)
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			GRPCRoute: mocks.GRPCRouteName,
		})

		err := pluginInstance.SetWeight(rollout, 40, []v1alpha1.WeightDestination{})
		assert.Empty(t, err.Error())
		updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, defaults.InProgressLabelValue, updatedGRPC.Labels[defaults.InProgressLabelKey])

		err = pluginInstance.SetWeight(rollout, 0, []v1alpha1.WeightDestination{})
		assert.Empty(t, err.Error())
		updatedGRPC, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		_, exists := updatedGRPC.Labels[defaults.InProgressLabelKey]
		assert.False(t, exists)
	})
	t.Run("SetTCPRouteWeight", func(t *testing.T) {
		var desiredWeight int32 = 30
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName,
			&GatewayAPITrafficRouting{
				Namespace: mocks.RolloutNamespace,
				TCPRoute:  mocks.TCPRouteName,
			})
		err := pluginInstance.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})

		assert.Empty(t, err.Error())
		updatedTCP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TCPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TCPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, 100-desiredWeight, *(updatedTCP.Spec.Rules[0].BackendRefs[0].Weight))
		assert.Equal(t, desiredWeight, *(updatedTCP.Spec.Rules[0].BackendRefs[1].Weight))
	})
	t.Run("SetTCPRouteWeightAddsAndRemovesLabel", func(t *testing.T) {
		tcpRoute := mocks.CreateTCPRouteWithLabels(mocks.TCPRouteName, nil)
		rpcPluginImp.GatewayAPIClientset = gwFake.NewSimpleClientset(&mocks.HTTPRouteObj, &mocks.GRPCRouteObj, tcpRoute, &mocks.TLSRouteObj)
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName,
			&GatewayAPITrafficRouting{
				Namespace: mocks.RolloutNamespace,
				TCPRoute:  mocks.TCPRouteName,
			})

		err := pluginInstance.SetWeight(rollout, 15, []v1alpha1.WeightDestination{})
		assert.Empty(t, err.Error())
		updatedTCP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TCPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TCPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, defaults.InProgressLabelValue, updatedTCP.Labels[defaults.InProgressLabelKey])

		err = pluginInstance.SetWeight(rollout, 0, []v1alpha1.WeightDestination{})
		assert.Empty(t, err.Error())
		updatedTCP, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TCPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TCPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		_, exists := updatedTCP.Labels[defaults.InProgressLabelKey]
		assert.False(t, exists)
	})
	t.Run("SetTLSRouteWeight", func(t *testing.T) {
		var desiredWeight int32 = 30
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName,
			&GatewayAPITrafficRouting{
				Namespace: mocks.RolloutNamespace,
				TLSRoute:  mocks.TLSRouteName,
			})
		err := pluginInstance.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})

		assert.Empty(t, err.Error())
		updatedTLS, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TLSRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TLSRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, 100-desiredWeight, *(updatedTLS.Spec.Rules[0].BackendRefs[0].Weight))
		assert.Equal(t, desiredWeight, *(updatedTLS.Spec.Rules[0].BackendRefs[1].Weight))
	})
	t.Run("SetTLSRouteWeightAddsAndRemovesLabel", func(t *testing.T) {
		tlsRoute := mocks.CreateTLSRouteWithLabels(mocks.TLSRouteName, nil)
		rpcPluginImp.GatewayAPIClientset = gwFake.NewSimpleClientset(&mocks.HTTPRouteObj, &mocks.GRPCRouteObj, &mocks.TCPPRouteObj, tlsRoute)
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName,
			&GatewayAPITrafficRouting{
				Namespace: mocks.RolloutNamespace,
				TLSRoute:  mocks.TLSRouteName,
			})

		err := pluginInstance.SetWeight(rollout, 60, []v1alpha1.WeightDestination{})
		assert.Empty(t, err.Error())
		updatedTLS, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TLSRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TLSRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, defaults.InProgressLabelValue, updatedTLS.Labels[defaults.InProgressLabelKey])

		err = pluginInstance.SetWeight(rollout, 0, []v1alpha1.WeightDestination{})
		assert.Empty(t, err.Error())
		updatedTLS, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TLSRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TLSRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		_, exists := updatedTLS.Labels[defaults.InProgressLabelKey]
		assert.False(t, exists)
	})
	t.Run("SetWeightViaRoutes", func(t *testing.T) {
		var desiredWeight int32 = 30
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName,
			&GatewayAPITrafficRouting{
				Namespace: mocks.RolloutNamespace,
				HTTPRoutes: []HTTPRoute{
					{
						Name:            mocks.HTTPRouteName,
						UseHeaderRoutes: true,
					},
				},
				TCPRoutes: []TCPRoute{
					{
						Name:            mocks.TCPRouteName,
						UseHeaderRoutes: true,
					},
				},
				TLSRoutes: []TLSRoute{
					{
						Name:            mocks.TLSRouteName,
						UseHeaderRoutes: true,
					},
				},
			})
		err := pluginInstance.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})

		assert.Empty(t, err.Error())
		updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, 100-desiredWeight, *(updatedHTTP.Spec.Rules[0].BackendRefs[0].Weight))
		assert.Equal(t, desiredWeight, *(updatedHTTP.Spec.Rules[0].BackendRefs[1].Weight))
		updatedTCP, getErr2 := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TCPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TCPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr2)
		assert.Equal(t, 100-desiredWeight, *(updatedTCP.Spec.Rules[0].BackendRefs[0].Weight))
		assert.Equal(t, desiredWeight, *(updatedTCP.Spec.Rules[0].BackendRefs[1].Weight))
		updatedTLS, getErr3 := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TLSRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TLSRouteName, metav1.GetOptions{})
		require.NoError(t, getErr3)
		assert.Equal(t, 100-desiredWeight, *(updatedTLS.Spec.Rules[0].BackendRefs[0].Weight))
		assert.Equal(t, desiredWeight, *(updatedTLS.Spec.Rules[0].BackendRefs[1].Weight))
	})
	t.Run("SetHTTPHeaderRoute", func(t *testing.T) {
		headerName := "X-Test"
		headerValue := "test"
		headerValueType := gatewayv1.HeaderMatchRegularExpression
		prefixedHeaderValue := "^" + headerValue + ".*"
		headerMatch := v1alpha1.StringMatch{
			Prefix: headerValue,
		}
		headerRouting := v1alpha1.SetHeaderRoute{
			Name: mocks.ManagedRouteName,
			Match: []v1alpha1.HeaderRoutingMatch{
				{
					HeaderName:  headerName,
					HeaderValue: &headerMatch,
				},
			},
		}
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			HTTPRoute: mocks.HTTPRouteName,
		})
		err := pluginInstance.SetHeaderRoute(rollout, &headerRouting)

		assert.Empty(t, err.Error())
		updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, mocks.ManagedRouteName, string(*updatedHTTP.Spec.Rules[1].Name))
		assert.Equal(t, headerName, string(updatedHTTP.Spec.Rules[1].Matches[0].Headers[0].Name))
		assert.Equal(t, prefixedHeaderValue, updatedHTTP.Spec.Rules[1].Matches[0].Headers[0].Value)
		assert.Equal(t, headerValueType, *updatedHTTP.Spec.Rules[1].Matches[0].Headers[0].Type)
	})
	t.Run("SetGRPCHeaderRoute", func(t *testing.T) {
		headerName := "X-Test"
		headerValue := "test"
		headerValueType := gatewayv1.GRPCHeaderMatchRegularExpression
		prefixedHeaderValue := "^" + headerValue + ".*"
		headerMatch := v1alpha1.StringMatch{
			Prefix: headerValue,
		}
		headerRouting := v1alpha1.SetHeaderRoute{
			Name: mocks.ManagedRouteName,
			Match: []v1alpha1.HeaderRoutingMatch{
				{
					HeaderName:  headerName,
					HeaderValue: &headerMatch,
				},
			},
		}
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			GRPCRoute: mocks.GRPCRouteName,
		})
		err := pluginInstance.SetHeaderRoute(rollout, &headerRouting)

		assert.Empty(t, err.Error())
		updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, mocks.ManagedRouteName, string(*updatedGRPC.Spec.Rules[1].Name))
		assert.Equal(t, headerName, string(updatedGRPC.Spec.Rules[1].Matches[0].Headers[0].Name))
		assert.Equal(t, prefixedHeaderValue, updatedGRPC.Spec.Rules[1].Matches[0].Headers[0].Value)
		assert.Equal(t, headerValueType, *updatedGRPC.Spec.Rules[1].Matches[0].Headers[0].Type)
	})
	t.Run("SetGRPCHeaderRouteWithFilters", func(t *testing.T) {
		// Create a GRPCRoute mock with filters
		grpcRouteWithFilters := mocks.GRPCRouteObj
		grpcRouteWithFilters.Spec.Rules[0].Filters = []gatewayv1.GRPCRouteFilter{
			{
				Type: gatewayv1.GRPCRouteFilterRequestHeaderModifier,
				RequestHeaderModifier: &gatewayv1.HTTPHeaderFilter{
					Add: []gatewayv1.HTTPHeader{
						{
							Name:  "X-Custom-Header",
							Value: "custom-value",
						},
					},
				},
			},
			{
				Type: gatewayv1.GRPCRouteFilterResponseHeaderModifier,
				ResponseHeaderModifier: &gatewayv1.HTTPHeaderFilter{
					Set: []gatewayv1.HTTPHeader{
						{
							Name:  "X-Response-Header",
							Value: "response-value",
						},
					},
				},
			},
		}

		// Update the plugin's GatewayAPIClientset with the new mock
		rpcPluginImp.GatewayAPIClientset = gwFake.NewSimpleClientset(&mocks.HTTPRouteObj, &grpcRouteWithFilters, &mocks.TCPPRouteObj, &mocks.TLSRouteObj)

		headerName := "X-Test"
		headerValue := "test"
		headerMatch := v1alpha1.StringMatch{
			Prefix: headerValue,
		}
		headerRouting := v1alpha1.SetHeaderRoute{
			Name: mocks.ManagedRouteName,
			Match: []v1alpha1.HeaderRoutingMatch{
				{
					HeaderName:  headerName,
					HeaderValue: &headerMatch,
				},
			},
		}
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			GRPCRoute: mocks.GRPCRouteName,
		})
		err := pluginInstance.SetHeaderRoute(rollout, &headerRouting)

		assert.Empty(t, err.Error())
		updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, mocks.ManagedRouteName, string(*updatedGRPC.Spec.Rules[1].Name))
		// Verify that the new header route rule (index 1) has the same filters as the original route rule (index 0)
		originalFilters := grpcRouteWithFilters.Spec.Rules[0].Filters
		newRouteFilters := updatedGRPC.Spec.Rules[1].Filters

		assert.Len(t, newRouteFilters, len(originalFilters), "New route should have same number of filters as original")

		// Verify first filter (RequestHeaderModifier)
		assert.Equal(t, originalFilters[0].Type, newRouteFilters[0].Type)
		assert.Equal(t, originalFilters[0].RequestHeaderModifier.Add[0].Name, newRouteFilters[0].RequestHeaderModifier.Add[0].Name)
		assert.Equal(t, originalFilters[0].RequestHeaderModifier.Add[0].Value, newRouteFilters[0].RequestHeaderModifier.Add[0].Value)

		// Verify second filter (ResponseHeaderModifier)
		assert.Equal(t, originalFilters[1].Type, newRouteFilters[1].Type)
		assert.Equal(t, originalFilters[1].ResponseHeaderModifier.Set[0].Name, newRouteFilters[1].ResponseHeaderModifier.Set[0].Name)
		assert.Equal(t, originalFilters[1].ResponseHeaderModifier.Set[0].Value, newRouteFilters[1].ResponseHeaderModifier.Set[0].Value)
	})
	t.Run("SetGRPCHeaderRouteWithoutFilters", func(t *testing.T) {
		// Create a GRPCRoute mock without filters (using the original mock which has no filters)
		grpcRouteWithoutFilters := mocks.GRPCRouteObj
		grpcRouteWithoutFilters.Spec.Rules[0].Filters = nil // Explicitly set to nil

		// Update the plugin's GatewayAPIClientset with the mock without filters
		rpcPluginImp.GatewayAPIClientset = gwFake.NewSimpleClientset(&mocks.HTTPRouteObj, &grpcRouteWithoutFilters, &mocks.TCPPRouteObj, &mocks.TLSRouteObj)

		headerName := "X-Test"
		headerValue := "test"
		headerMatch := v1alpha1.StringMatch{
			Prefix: headerValue,
		}
		headerRouting := v1alpha1.SetHeaderRoute{
			Name: mocks.ManagedRouteName,
			Match: []v1alpha1.HeaderRoutingMatch{
				{
					HeaderName:  headerName,
					HeaderValue: &headerMatch,
				},
			},
		}
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			GRPCRoute: mocks.GRPCRouteName,
		})
		err := pluginInstance.SetHeaderRoute(rollout, &headerRouting)

		assert.Empty(t, err.Error())
		updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, mocks.ManagedRouteName, string(*updatedGRPC.Spec.Rules[1].Name))
		// Verify that the new header route rule (index 1) has no filters, same as the original route rule (index 0)
		originalFilters := grpcRouteWithoutFilters.Spec.Rules[0].Filters
		newRouteFilters := updatedGRPC.Spec.Rules[1].Filters

		assert.Nil(t, originalFilters, "Original route should have no filters")
		assert.Len(t, newRouteFilters, len(originalFilters), "New route should have same number of filters as original (none)")
		assert.Empty(t, newRouteFilters, "New route should have no filters when original has none")
	})
	t.Run("SetHTTPHeaderRouteWithFilters", func(t *testing.T) {
		// Create an HTTPRoute mock with filters
		httpRouteWithFilters := mocks.HTTPRouteObj
		httpRouteWithFilters.Spec.Rules[0].Filters = []gatewayv1.HTTPRouteFilter{
			{
				Type: gatewayv1.HTTPRouteFilterRequestHeaderModifier,
				RequestHeaderModifier: &gatewayv1.HTTPHeaderFilter{
					Add: []gatewayv1.HTTPHeader{
						{
							Name:  "X-Custom-Header",
							Value: "custom-value",
						},
					},
				},
			},
			{
				Type: gatewayv1.HTTPRouteFilterResponseHeaderModifier,
				ResponseHeaderModifier: &gatewayv1.HTTPHeaderFilter{
					Set: []gatewayv1.HTTPHeader{
						{
							Name:  "X-Response-Header",
							Value: "response-value",
						},
					},
				},
			},
		}

		// Update the plugin's GatewayAPIClientset with the new mock
		rpcPluginImp.GatewayAPIClientset = gwFake.NewSimpleClientset(&httpRouteWithFilters, &mocks.GRPCRouteObj, &mocks.TCPPRouteObj, &mocks.TLSRouteObj)

		headerName := "X-Test"
		headerValue := "test"
		headerMatch := v1alpha1.StringMatch{
			Prefix: headerValue,
		}
		headerRouting := v1alpha1.SetHeaderRoute{
			Name: mocks.ManagedRouteName,
			Match: []v1alpha1.HeaderRoutingMatch{
				{
					HeaderName:  headerName,
					HeaderValue: &headerMatch,
				},
			},
		}
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			HTTPRoute: mocks.HTTPRouteName,
		})
		err := pluginInstance.SetHeaderRoute(rollout, &headerRouting)

		assert.Empty(t, err.Error())
		updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, mocks.ManagedRouteName, string(*updatedHTTP.Spec.Rules[1].Name))
		// Verify that the new header route rule (index 1) has the same filters as the original route rule (index 0)
		originalFilters := httpRouteWithFilters.Spec.Rules[0].Filters
		newRouteFilters := updatedHTTP.Spec.Rules[1].Filters

		assert.Len(t, newRouteFilters, len(originalFilters), "New route should have same number of filters as original")

		// Verify first filter (RequestHeaderModifier)
		assert.Equal(t, originalFilters[0].Type, newRouteFilters[0].Type)
		assert.Equal(t, originalFilters[0].RequestHeaderModifier.Add[0].Name, newRouteFilters[0].RequestHeaderModifier.Add[0].Name)
		assert.Equal(t, originalFilters[0].RequestHeaderModifier.Add[0].Value, newRouteFilters[0].RequestHeaderModifier.Add[0].Value)

		// Verify second filter (ResponseHeaderModifier)
		assert.Equal(t, originalFilters[1].Type, newRouteFilters[1].Type)
		assert.Equal(t, originalFilters[1].ResponseHeaderModifier.Set[0].Name, newRouteFilters[1].ResponseHeaderModifier.Set[0].Name)
		assert.Equal(t, originalFilters[1].ResponseHeaderModifier.Set[0].Value, newRouteFilters[1].ResponseHeaderModifier.Set[0].Value)
	})
	t.Run("SetHTTPHeaderRouteWithoutFilters", func(t *testing.T) {
		// Create an HTTPRoute mock without filters (using the original mock which has no filters)
		httpRouteWithoutFilters := mocks.HTTPRouteObj
		httpRouteWithoutFilters.Spec.Rules[0].Filters = nil // Explicitly set to nil

		// Update the plugin's GatewayAPIClientset with the mock without filters
		rpcPluginImp.GatewayAPIClientset = gwFake.NewSimpleClientset(&httpRouteWithoutFilters, &mocks.GRPCRouteObj, &mocks.TCPPRouteObj, &mocks.TLSRouteObj)

		headerName := "X-Test"
		headerValue := "test"
		headerMatch := v1alpha1.StringMatch{
			Prefix: headerValue,
		}
		headerRouting := v1alpha1.SetHeaderRoute{
			Name: mocks.ManagedRouteName,
			Match: []v1alpha1.HeaderRoutingMatch{
				{
					HeaderName:  headerName,
					HeaderValue: &headerMatch,
				},
			},
		}
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			HTTPRoute: mocks.HTTPRouteName,
		})
		err := pluginInstance.SetHeaderRoute(rollout, &headerRouting)

		assert.Empty(t, err.Error())
		updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Equal(t, mocks.ManagedRouteName, string(*updatedHTTP.Spec.Rules[1].Name))
		// Verify that the new header route rule (index 1) has no filters, same as the original route rule (index 0)
		originalFilters := httpRouteWithoutFilters.Spec.Rules[0].Filters
		newRouteFilters := updatedHTTP.Spec.Rules[1].Filters

		assert.Nil(t, originalFilters, "Original route should have no filters")
		assert.Len(t, newRouteFilters, len(originalFilters), "New route should have same number of filters as original (none)")
		assert.Empty(t, newRouteFilters, "New route should have no filters when original has none")
	})
	t.Run("RemoveHTTPManagedRoutes", func(t *testing.T) {
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			HTTPRoute: mocks.HTTPRouteName,
		})
		err := pluginInstance.RemoveManagedRoutes(rollout)

		assert.Empty(t, err.Error())
		updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Len(t, updatedHTTP.Spec.Rules, 1)
	})
	t.Run("RemoveGRPCManagedRoutes", func(t *testing.T) {
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			GRPCRoute: mocks.GRPCRouteName,
		})
		err := pluginInstance.RemoveManagedRoutes(rollout)

		assert.Empty(t, err.Error())
		updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Len(t, updatedGRPC.Spec.Rules, 1)
	})
	t.Run("SetWeightDoesNotClobberHTTPHeaderRouteWeight", func(t *testing.T) {
		// Reproduces issues #158 and #169: SetWeight(0) must not touch the canary
		// BackendRef weight in a plugin-injected header-routing rule.
		httpRoute := mocks.HTTPRouteObj
		rpcPluginImp.GatewayAPIClientset = gwFake.NewSimpleClientset(&httpRoute, &mocks.GRPCRouteObj, &mocks.TCPPRouteObj, &mocks.TLSRouteObj)

		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			HTTPRoute: mocks.HTTPRouteName,
		})

		// Create the header route rule first (as happens when setHeaderRoute runs before setWeight)
		headerRouting := v1alpha1.SetHeaderRoute{
			Name: mocks.ManagedRouteName,
			Match: []v1alpha1.HeaderRoutingMatch{
				{
					HeaderName:  "X-Canary",
					HeaderValue: &v1alpha1.StringMatch{Exact: "true"},
				},
			},
		}
		err := pluginInstance.SetHeaderRoute(rollout, &headerRouting)
		assert.Empty(t, err.Error())
		updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Len(t, updatedHTTP.Spec.Rules, 2)
		assert.Equal(t, mocks.ManagedRouteName, string(*updatedHTTP.Spec.Rules[1].Name))

		// Now call SetWeight(0) — the header rule's canary weight must remain nil
		err = pluginInstance.SetWeight(rollout, 0, []v1alpha1.WeightDestination{})
		assert.Empty(t, err.Error())

		updatedHTTP, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		// Weight-splitting rule (index 0): stable=100, canary=0
		assert.Equal(t, int32(100), *updatedHTTP.Spec.Rules[0].BackendRefs[0].Weight)
		assert.Equal(t, int32(0), *updatedHTTP.Spec.Rules[0].BackendRefs[1].Weight)
		// Header-route rule (index 1): canary BackendRef weight must be untouched (nil)
		assert.Nil(t, updatedHTTP.Spec.Rules[1].BackendRefs[0].Weight)
	})
	t.Run("SetWeightDoesNotClobberGRPCHeaderRouteWeight", func(t *testing.T) {
		// Reproduces issues #158 and #169 for GRPCRoute: SetWeight(0) must not touch
		// the canary BackendRef weight in a plugin-injected header-routing rule.
		grpcRoute := mocks.GRPCRouteObj
		rpcPluginImp.GatewayAPIClientset = gwFake.NewSimpleClientset(&mocks.HTTPRouteObj, &grpcRoute, &mocks.TCPPRouteObj, &mocks.TLSRouteObj)

		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			GRPCRoute: mocks.GRPCRouteName,
		})

		// Create the header route rule first
		headerRouting := v1alpha1.SetHeaderRoute{
			Name: mocks.ManagedRouteName,
			Match: []v1alpha1.HeaderRoutingMatch{
				{
					HeaderName:  "X-Canary",
					HeaderValue: &v1alpha1.StringMatch{Exact: "true"},
				},
			},
		}
		err := pluginInstance.SetHeaderRoute(rollout, &headerRouting)
		assert.Empty(t, err.Error())
		updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		assert.Len(t, updatedGRPC.Spec.Rules, 2)
		assert.Equal(t, mocks.ManagedRouteName, string(*updatedGRPC.Spec.Rules[1].Name))

		// Now call SetWeight(0) — the header rule's canary weight must remain nil
		err = pluginInstance.SetWeight(rollout, 0, []v1alpha1.WeightDestination{})
		assert.Empty(t, err.Error())

		updatedGRPC, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, getErr)
		// Weight-splitting rule (index 0): stable=100, canary=0
		assert.Equal(t, int32(100), *updatedGRPC.Spec.Rules[0].BackendRefs[0].Weight)
		assert.Equal(t, int32(0), *updatedGRPC.Spec.Rules[0].BackendRefs[1].Weight)
		// Header-route rule (index 1): canary BackendRef weight must be untouched (nil)
		assert.Nil(t, updatedGRPC.Spec.Rules[1].BackendRefs[0].Weight)
	})

	// Canceling should cause an exit
	cancel()
	<-closeCh
}

func TestPrefixHeaderMatchRegex(t *testing.T) {
	// Gateway API has no prefix header match, so a prefix is expressed as a regular
	// expression. Implementations differ in how they apply it: Envoy based ones match
	// the whole header value, Traefik uses an unanchored search. The expression must
	// therefore be anchored and the prefix escaped so it only matches values that
	// literally start with the prefix under both interpretations.
	testCases := []struct {
		prefix      string
		expected    string
		matching    []string
		nonMatching []string
	}{
		{
			prefix:      "canary",
			expected:    "^canary.*",
			matching:    []string{"canary", "canary-v2"},
			nonMatching: []string{"not-canary", "xcanaryx", ""},
		},
		{
			prefix:      "v1.0",
			expected:    "^v1\\.0.*",
			matching:    []string{"v1.0", "v1.0-beta"},
			nonMatching: []string{"v1x0", "av1.0"},
		},
		{
			prefix:      "a+b",
			expected:    "^a\\+b.*",
			matching:    []string{"a+b", "a+bc"},
			nonMatching: []string{"aab", "ab"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.prefix, func(t *testing.T) {
			actual := prefixHeaderMatchRegex(tc.prefix)
			assert.Equal(t, tc.expected, actual)

			search := regexp.MustCompile(actual)                // unanchored search, as Traefik does
			whole := regexp.MustCompile("^(?:" + actual + ")$") // whole value match, as Envoy does
			for _, value := range tc.matching {
				assert.True(t, search.MatchString(value), "search should match %q", value)
				assert.True(t, whole.MatchString(value), "whole match should match %q", value)
			}
			for _, value := range tc.nonMatching {
				assert.False(t, search.MatchString(value), "search should not match %q", value)
				assert.False(t, whole.MatchString(value), "whole match should not match %q", value)
			}
		})
	}
}

func TestHeaderRouteRuleListPrefixIsEscapedAndAnchored(t *testing.T) {
	headerRouting := &v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{
				HeaderName:  "X-Version",
				HeaderValue: &v1alpha1.StringMatch{Prefix: "v1.0"},
			},
		},
	}

	httpMatches, rpcErr := getHTTPHeaderRouteRuleList(headerRouting)
	assert.Empty(t, rpcErr.Error())
	assert.Equal(t, gatewayv1.HeaderMatchRegularExpression, *httpMatches[0].Type)
	assert.Equal(t, "^v1\\.0.*", httpMatches[0].Value)

	grpcMatches, rpcErr := getGRPCHeaderRouteRuleList(headerRouting)
	assert.Empty(t, rpcErr.Error())
	assert.Equal(t, gatewayv1.GRPCHeaderMatchRegularExpression, *grpcMatches[0].Type)
	assert.Equal(t, "^v1\\.0.*", grpcMatches[0].Value)
}

func TestHTTPRouteWithSelector(t *testing.T) {
	// Simple test to verify selector parsing works
	config := &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRouteSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"app":            "test-app",
				"canary-enabled": "true",
			},
		},
	}

	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, config)

	// Just test that config parsing works with selector
	assert.NotNil(t, rollout)
	assert.NotNil(t, rollout.Spec.Strategy.Canary.TrafficRouting.Plugins[PluginName])

	// Parse back the config to verify selector is preserved
	var parsedConfig GatewayAPITrafficRouting
	err := json.Unmarshal(rollout.Spec.Strategy.Canary.TrafficRouting.Plugins[PluginName], &parsedConfig)
	require.NoError(t, err)
	assert.NotNil(t, parsedConfig.HTTPRouteSelector)
	assert.Equal(t, "test-app", parsedConfig.HTTPRouteSelector.MatchLabels["app"])
	assert.Equal(t, "true", parsedConfig.HTTPRouteSelector.MatchLabels["canary-enabled"])
}

func TestCombinedSelectorAndExplicitRoute(t *testing.T) {
	// Test that both selector and explicit route can coexist
	config := &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: "explicit-route",
		HTTPRouteSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{
				"app": "test-app",
			},
		},
	}

	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, config)

	// Parse config to verify both are preserved
	parsedConfig, err := getGatewayAPITrafficRoutingConfig(rollout)
	require.NoError(t, err)
	assert.NotNil(t, parsedConfig.HTTPRouteSelector)
	assert.Equal(t, "explicit-route", parsedConfig.HTTPRoute)

	// After insertGatewayAPIRouteLists, we should have the explicit route in the list
	assert.Len(t, parsedConfig.HTTPRoutes, 1)
	assert.Equal(t, "explicit-route", parsedConfig.HTTPRoutes[0].Name)
}

func TestNamespaceDefaulting(t *testing.T) {
	t.Run("DefaultsToRolloutNamespaceWhenNotSpecified", func(t *testing.T) {
		// Create a rollout with namespace "my-namespace" but config without namespace
		config := &GatewayAPITrafficRouting{
			// Namespace intentionally not set (empty string)
			HTTPRoute: mocks.HTTPRouteName,
		}
		rolloutNamespace := "my-namespace"
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, config, rolloutNamespace)

		// Parse the config - this is where namespace defaulting should happen
		parsedConfig, err := getGatewayAPITrafficRoutingConfig(rollout)

		require.NoError(t, err)
		// Before the fix, this would be empty string. After the fix, it should default to rollout's namespace.
		assert.Equal(t, rolloutNamespace, parsedConfig.Namespace, "Namespace should default to rollout's namespace when not specified")
	})

	t.Run("UsesExplicitNamespaceWhenSpecified", func(t *testing.T) {
		// Create a rollout with explicit namespace in config
		explicitNamespace := "explicit-namespace"
		config := &GatewayAPITrafficRouting{
			Namespace: explicitNamespace,
			HTTPRoute: mocks.HTTPRouteName,
		}
		rolloutNamespace := "rollout-namespace"
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, config, rolloutNamespace)

		// Parse the config
		parsedConfig, err := getGatewayAPITrafficRoutingConfig(rollout)

		require.NoError(t, err)
		// Should use the explicitly specified namespace, not the rollout's namespace
		assert.Equal(t, explicitNamespace, parsedConfig.Namespace, "Should use explicit namespace when specified")
	})

	t.Run("DefaultsToRolloutNamespaceWithEmptyString", func(t *testing.T) {
		// Explicitly set namespace to empty string
		config := &GatewayAPITrafficRouting{
			Namespace: "", // Explicitly empty
			GRPCRoute: mocks.GRPCRouteName,
		}
		rolloutNamespace := "another-namespace"
		rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, config, rolloutNamespace)

		parsedConfig, err := getGatewayAPITrafficRoutingConfig(rollout)

		require.NoError(t, err)
		assert.Equal(t, rolloutNamespace, parsedConfig.Namespace, "Empty namespace should default to rollout's namespace")
	})
}

func newRollout(stableSvc, canarySvc string, config *GatewayAPITrafficRouting, namespace ...string) *v1alpha1.Rollout {
	ns := mocks.RolloutNamespace
	if len(namespace) > 0 {
		ns = namespace[0]
	}
	encodedConfig, err := json.Marshal(config)
	if err != nil {
		log.Fatal(err)
	}
	return &v1alpha1.Rollout{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rollout",
			Namespace: ns,
		},
		Spec: v1alpha1.RolloutSpec{
			Strategy: v1alpha1.RolloutStrategy{
				Canary: &v1alpha1.CanaryStrategy{
					StableService: stableSvc,
					CanaryService: canarySvc,
					TrafficRouting: &v1alpha1.RolloutTrafficRouting{
						ManagedRoutes: []v1alpha1.MangedRoutes{
							{
								Name: mocks.ManagedRouteName,
							},
						},
						Plugins: map[string]json.RawMessage{
							PluginName: encodedConfig,
						},
					},
				},
			},
		},
	}
}

// Helper function to create HTTPRoute with various match criteria for testing
func createHTTPRouteWithMatches(name string, headers []gatewayv1.HTTPHeaderMatch, method *gatewayv1.HTTPMethod, queryParams []gatewayv1.HTTPQueryParamMatch, path *gatewayv1.HTTPPathMatch) *gatewayv1.HTTPRoute {
	port := gatewayv1.PortNumber(80)
	stableWeight := int32(100)
	canaryWeight := int32(0)

	match := gatewayv1.HTTPRouteMatch{}
	if len(headers) > 0 {
		match.Headers = headers
	}
	if method != nil {
		match.Method = method
	}
	if len(queryParams) > 0 {
		match.QueryParams = queryParams
	}
	if path != nil {
		match.Path = path
	}

	return &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: mocks.RolloutNamespace,
		},
		Spec: gatewayv1.HTTPRouteSpec{
			Rules: []gatewayv1.HTTPRouteRule{
				{
					BackendRefs: []gatewayv1.HTTPBackendRef{
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: mocks.StableServiceName,
									Port: &port,
								},
								Weight: &stableWeight,
							},
						},
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: mocks.CanaryServiceName,
									Port: &port,
								},
								Weight: &canaryWeight,
							},
						},
					},
					Matches: []gatewayv1.HTTPRouteMatch{match},
				},
			},
		},
	}
}

// Helper function to create GRPCRoute with various match criteria for testing
func createGRPCRouteWithMatches(name string, headers []gatewayv1.GRPCHeaderMatch, method *gatewayv1.GRPCMethodMatch) *gatewayv1.GRPCRoute {
	port := gatewayv1.PortNumber(80)
	stableWeight := int32(100)
	canaryWeight := int32(0)

	match := gatewayv1.GRPCRouteMatch{}
	if len(headers) > 0 {
		match.Headers = headers
	}
	if method != nil {
		match.Method = method
	}

	return &gatewayv1.GRPCRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: mocks.RolloutNamespace,
		},
		Spec: gatewayv1.GRPCRouteSpec{
			Rules: []gatewayv1.GRPCRouteRule{
				{
					BackendRefs: []gatewayv1.GRPCBackendRef{
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: mocks.StableServiceName,
									Port: &port,
								},
								Weight: &stableWeight,
							},
						},
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: mocks.CanaryServiceName,
									Port: &port,
								},
								Weight: &canaryWeight,
							},
						},
					},
					Matches: []gatewayv1.GRPCRouteMatch{match},
				},
			},
		},
	}
}

// Tests to verify that SetHeaderRoute preserves and merges existing match criteria

// TestSetHTTPHeaderRouteWithExistingHeaders verifies that when adding canary header-based routing
// to an HTTPRoute that already has header match criteria (e.g., Host header), the plugin preserves
// the original headers and merges them with the new canary headers. This ensures that existing
// routing rules based on headers continue to work alongside the new canary routing.
func TestSetHTTPHeaderRouteWithExistingHeaders(t *testing.T) {
	// Create HTTPRoute with existing header match
	existingHeaderType := gatewayv1.HeaderMatchExact
	existingHeaders := []gatewayv1.HTTPHeaderMatch{
		{
			Type:  &existingHeaderType,
			Name:  "Host",
			Value: "example.com",
		},
	}
	httpRoute := createHTTPRouteWithMatches(mocks.HTTPRouteName, existingHeaders, nil, nil, nil)

	// Setup plugin
	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}

	// Setup canary header
	canaryHeaderName := "X-Canary"
	canaryHeaderValue := "true"
	headerMatch := v1alpha1.StringMatch{
		Exact: canaryHeaderValue,
	}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{
				HeaderName:  canaryHeaderName,
				HeaderValue: &headerMatch,
			},
		},
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	// Call SetHeaderRoute
	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedHTTP.Spec.Rules[1].Name))

	// Verify that managed route (index 1) includes BOTH original header AND canary header
	managedRouteMatches := updatedHTTP.Spec.Rules[1].Matches
	assert.NotEmpty(t, managedRouteMatches, "Managed route should have matches")

	// Verify headers are merged correctly
	if len(managedRouteMatches) > 0 && len(managedRouteMatches[0].Headers) > 0 {
		headers := managedRouteMatches[0].Headers
		assert.Len(t, headers, 2, "Should have both original and canary headers")

		// Check if both headers are present
		hasOriginalHeader := false
		hasCanaryHeader := false
		for _, h := range headers {
			if string(h.Name) == "Host" && h.Value == "example.com" {
				hasOriginalHeader = true
			}
			if string(h.Name) == canaryHeaderName {
				hasCanaryHeader = true
			}
		}
		assert.True(t, hasOriginalHeader, "Original Host header should be preserved")
		assert.True(t, hasCanaryHeader, "Canary header should be added")
	} else {
		t.Fatal("Managed route should have at least one match with headers")
	}
}

// TestSetHTTPHeaderRouteWithExistingMethod verifies that when adding canary header-based routing
// to an HTTPRoute that already has HTTP method match criteria (e.g., POST), the plugin preserves
// the original method specification. This ensures method-based routing continues to function
// correctly when canary headers are added for progressive delivery.
func TestSetHTTPHeaderRouteWithExistingMethod(t *testing.T) {
	// Create HTTPRoute with existing method match
	postMethod := gatewayv1.HTTPMethodPost
	httpRoute := createHTTPRouteWithMatches(mocks.HTTPRouteName, nil, &postMethod, nil, nil)

	// Setup plugin
	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}

	// Setup canary header
	canaryHeaderName := "X-Canary"
	canaryHeaderValue := "true"
	headerMatch := v1alpha1.StringMatch{
		Exact: canaryHeaderValue,
	}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{
				HeaderName:  canaryHeaderName,
				HeaderValue: &headerMatch,
			},
		},
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	// Call SetHeaderRoute
	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedHTTP.Spec.Rules[1].Name))

	// Verify that managed route (index 1) includes BOTH method AND canary header
	managedRouteMatches := updatedHTTP.Spec.Rules[1].Matches
	assert.NotEmpty(t, managedRouteMatches, "Managed route should have matches")

	// Verify method and headers are both preserved
	if len(managedRouteMatches) > 0 {
		match := managedRouteMatches[0]
		assert.NotNil(t, match.Method, "Method should be preserved")
		if match.Method != nil {
			assert.Equal(t, postMethod, *match.Method, "POST method should be preserved")
		}
		assert.NotEmpty(t, match.Headers, "Canary headers should be present")
	} else {
		t.Fatal("Managed route should have at least one match")
	}
}

// TestSetHTTPHeaderRouteWithExistingQueryParams verifies that when adding canary header-based
// routing to an HTTPRoute that already has query parameter match criteria (e.g., version=v2),
// the plugin preserves the original query parameter specifications. This ensures query
// parameter-based routing continues to work correctly alongside canary header routing.
func TestSetHTTPHeaderRouteWithExistingQueryParams(t *testing.T) {
	// Create HTTPRoute with existing query param matches
	queryParamType := gatewayv1.QueryParamMatchExact
	queryParams := []gatewayv1.HTTPQueryParamMatch{
		{
			Type:  &queryParamType,
			Name:  "version",
			Value: "v2",
		},
	}
	httpRoute := createHTTPRouteWithMatches(mocks.HTTPRouteName, nil, nil, queryParams, nil)

	// Setup plugin
	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}

	// Setup canary header
	canaryHeaderName := "X-Canary"
	canaryHeaderValue := "true"
	headerMatch := v1alpha1.StringMatch{
		Exact: canaryHeaderValue,
	}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{
				HeaderName:  canaryHeaderName,
				HeaderValue: &headerMatch,
			},
		},
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	// Call SetHeaderRoute
	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedHTTP.Spec.Rules[1].Name))

	// Verify that managed route (index 1) includes BOTH query params AND canary header
	managedRouteMatches := updatedHTTP.Spec.Rules[1].Matches
	assert.NotEmpty(t, managedRouteMatches, "Managed route should have matches")

	// Verify query params and headers are both preserved
	if len(managedRouteMatches) > 0 {
		match := managedRouteMatches[0]
		assert.NotEmpty(t, match.QueryParams, "Query params should be preserved")
		if len(match.QueryParams) > 0 {
			assert.Equal(t, "version", string(match.QueryParams[0].Name))
			assert.Equal(t, "v2", match.QueryParams[0].Value)
		}
		assert.NotEmpty(t, match.Headers, "Canary headers should be present")
	} else {
		t.Fatal("Managed route should have at least one match")
	}
}

// TestSetHTTPHeaderRouteWithMultipleExistingHeaders verifies that when adding canary header-based
// routing to an HTTPRoute that already has multiple header match criteria (e.g., Host and User-Agent),
// the plugin preserves all original headers and merges them with the new canary headers. This ensures
// complex header-based routing rules continue to work when implementing progressive delivery.
func TestSetHTTPHeaderRouteWithMultipleExistingHeaders(t *testing.T) {
	// Create HTTPRoute with multiple existing header matches
	exactType := gatewayv1.HeaderMatchExact
	regexType := gatewayv1.HeaderMatchRegularExpression
	existingHeaders := []gatewayv1.HTTPHeaderMatch{
		{
			Type:  &exactType,
			Name:  "Host",
			Value: "example.com",
		},
		{
			Type:  &regexType,
			Name:  "User-Agent",
			Value: ".*Mobile.*",
		},
	}
	httpRoute := createHTTPRouteWithMatches(mocks.HTTPRouteName, existingHeaders, nil, nil, nil)

	// Setup plugin
	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}

	// Setup canary header
	canaryHeaderName := "X-Canary"
	canaryHeaderValue := "true"
	headerMatch := v1alpha1.StringMatch{
		Exact: canaryHeaderValue,
	}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{
				HeaderName:  canaryHeaderName,
				HeaderValue: &headerMatch,
			},
		},
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	// Call SetHeaderRoute
	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedHTTP.Spec.Rules[1].Name))

	// Verify that managed route (index 1) includes ALL original headers plus canary header
	managedRouteMatches := updatedHTTP.Spec.Rules[1].Matches
	assert.NotEmpty(t, managedRouteMatches, "Managed route should have matches")

	// Verify all headers are merged correctly
	if len(managedRouteMatches) > 0 && len(managedRouteMatches[0].Headers) > 0 {
		headers := managedRouteMatches[0].Headers
		assert.Len(t, headers, 3, "Should have 2 original headers plus 1 canary header")

		// Check for all three headers
		hasHostHeader := false
		hasUserAgentHeader := false
		hasCanaryHeader := false
		for _, h := range headers {
			if string(h.Name) == "Host" {
				hasHostHeader = true
			}
			if string(h.Name) == "User-Agent" {
				hasUserAgentHeader = true
			}
			if string(h.Name) == canaryHeaderName {
				hasCanaryHeader = true
			}
		}
		assert.True(t, hasHostHeader, "Original Host header should be preserved")
		assert.True(t, hasUserAgentHeader, "Original User-Agent header should be preserved")
		assert.True(t, hasCanaryHeader, "Canary header should be added")
	} else {
		t.Fatal("Managed route should have at least one match with headers")
	}
}

// TestSetHTTPHeaderRouteWithCombinedMatches verifies that when adding canary header-based routing
// to an HTTPRoute that has multiple types of match criteria (headers, HTTP method, query parameters,
// and path), the plugin preserves all original match criteria and merges headers appropriately. This
// ensures comprehensive routing rules with multiple conditions continue to work during canary deployments.
func TestSetHTTPHeaderRouteWithCombinedMatches(t *testing.T) {
	// Create HTTPRoute with headers, method, query params, and path
	exactType := gatewayv1.HeaderMatchExact
	existingHeaders := []gatewayv1.HTTPHeaderMatch{
		{
			Type:  &exactType,
			Name:  "Host",
			Value: "example.com",
		},
	}
	postMethod := gatewayv1.HTTPMethodPost
	queryParamType := gatewayv1.QueryParamMatchExact
	queryParams := []gatewayv1.HTTPQueryParamMatch{
		{
			Type:  &queryParamType,
			Name:  "version",
			Value: "v2",
		},
	}
	pathType := gatewayv1.PathMatchPathPrefix
	pathValue := "/api"
	path := &gatewayv1.HTTPPathMatch{
		Type:  &pathType,
		Value: &pathValue,
	}

	httpRoute := createHTTPRouteWithMatches(mocks.HTTPRouteName, existingHeaders, &postMethod, queryParams, path)

	// Setup plugin
	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}

	// Setup canary header
	canaryHeaderName := "X-Canary"
	canaryHeaderValue := "true"
	headerMatch := v1alpha1.StringMatch{
		Exact: canaryHeaderValue,
	}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{
				HeaderName:  canaryHeaderName,
				HeaderValue: &headerMatch,
			},
		},
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	// Call SetHeaderRoute
	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedHTTP.Spec.Rules[1].Name))

	// Verify that managed route (index 1) includes ALL original match criteria plus canary header
	managedRouteMatches := updatedHTTP.Spec.Rules[1].Matches
	assert.NotEmpty(t, managedRouteMatches, "Managed route should have matches")

	// Verify all match criteria are preserved
	if len(managedRouteMatches) > 0 {
		match := managedRouteMatches[0]

		// Check headers (should have both original and canary)
		assert.NotEmpty(t, match.Headers, "Headers should be present")
		if len(match.Headers) > 0 {
			assert.Len(t, match.Headers, 2, "Should have original Host header and canary header")
		}

		// Check method
		assert.NotNil(t, match.Method, "Method should be preserved")
		if match.Method != nil {
			assert.Equal(t, postMethod, *match.Method, "POST method should be preserved")
		}

		// Check query params
		assert.NotEmpty(t, match.QueryParams, "Query params should be preserved")
		if len(match.QueryParams) > 0 {
			assert.Equal(t, "version", string(match.QueryParams[0].Name))
			assert.Equal(t, "v2", match.QueryParams[0].Value)
		}

		// Check path
		assert.NotNil(t, match.Path, "Path should be preserved")
		if match.Path != nil {
			assert.Equal(t, "/api", *match.Path.Value)
		}
	} else {
		t.Fatal("Managed route should have at least one match")
	}
}

// TestSetGRPCHeaderRouteWithExistingHeaders verifies that when adding canary header-based routing
// to a GRPCRoute that already has header match criteria (e.g., Host header), the plugin preserves
// the original headers and merges them with the new canary headers. This ensures that existing
// gRPC routing rules based on headers continue to work alongside the new canary routing.
func TestSetGRPCHeaderRouteWithExistingHeaders(t *testing.T) {
	// Create GRPCRoute with existing header match
	exactType := gatewayv1.GRPCHeaderMatchExact
	existingHeaders := []gatewayv1.GRPCHeaderMatch{
		{
			Type:  &exactType,
			Name:  "Host",
			Value: "example.com",
		},
	}
	grpcRoute := createGRPCRouteWithMatches(mocks.GRPCRouteName, existingHeaders, nil)

	// Setup plugin
	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(grpcRoute),
	}

	// Setup canary header
	canaryHeaderName := "X-Canary"
	canaryHeaderValue := "true"
	headerMatch := v1alpha1.StringMatch{
		Exact: canaryHeaderValue,
	}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{
				HeaderName:  canaryHeaderName,
				HeaderValue: &headerMatch,
			},
		},
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		GRPCRoute: mocks.GRPCRouteName,
	})

	// Call SetHeaderRoute
	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedGRPC.Spec.Rules[1].Name))

	// Verify that managed route (index 1) includes BOTH original header AND canary header
	managedRouteMatches := updatedGRPC.Spec.Rules[1].Matches
	assert.NotEmpty(t, managedRouteMatches, "Managed route should have matches")

	// Verify headers are merged correctly
	if len(managedRouteMatches) > 0 && len(managedRouteMatches[0].Headers) > 0 {
		headers := managedRouteMatches[0].Headers
		assert.Len(t, headers, 2, "Should have both original and canary headers")

		// Check if both headers are present
		hasOriginalHeader := false
		hasCanaryHeader := false
		for _, h := range headers {
			if string(h.Name) == "Host" && h.Value == "example.com" {
				hasOriginalHeader = true
			}
			if string(h.Name) == canaryHeaderName {
				hasCanaryHeader = true
			}
		}
		assert.True(t, hasOriginalHeader, "Original Host header should be preserved")
		assert.True(t, hasCanaryHeader, "Canary header should be added")
	} else {
		t.Fatal("Managed route should have at least one match with headers")
	}
}

// TestSetGRPCHeaderRouteWithMultipleExistingHeaders verifies that when adding canary header-based
// routing to a GRPCRoute that already has multiple header match criteria (e.g., Host and User-Agent),
// the plugin preserves all original headers and merges them with the new canary headers. This ensures
// complex gRPC header-based routing rules continue to work when implementing progressive delivery.
func TestSetGRPCHeaderRouteWithMultipleExistingHeaders(t *testing.T) {
	// Create GRPCRoute with multiple existing header matches
	exactType := gatewayv1.GRPCHeaderMatchExact
	regexType := gatewayv1.GRPCHeaderMatchRegularExpression
	existingHeaders := []gatewayv1.GRPCHeaderMatch{
		{
			Type:  &exactType,
			Name:  "Host",
			Value: "example.com",
		},
		{
			Type:  &regexType,
			Name:  "User-Agent",
			Value: ".*gRPC.*",
		},
	}
	grpcRoute := createGRPCRouteWithMatches(mocks.GRPCRouteName, existingHeaders, nil)

	// Setup plugin
	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(grpcRoute),
	}

	// Setup canary header
	canaryHeaderName := "X-Canary"
	canaryHeaderValue := "true"
	headerMatch := v1alpha1.StringMatch{
		Exact: canaryHeaderValue,
	}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{
				HeaderName:  canaryHeaderName,
				HeaderValue: &headerMatch,
			},
		},
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		GRPCRoute: mocks.GRPCRouteName,
	})

	// Call SetHeaderRoute
	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedGRPC.Spec.Rules[1].Name))

	// Verify that managed route (index 1) includes ALL original headers plus canary header
	managedRouteMatches := updatedGRPC.Spec.Rules[1].Matches
	assert.NotEmpty(t, managedRouteMatches, "Managed route should have matches")

	// Verify all headers are merged correctly
	if len(managedRouteMatches) > 0 && len(managedRouteMatches[0].Headers) > 0 {
		headers := managedRouteMatches[0].Headers
		assert.Len(t, headers, 3, "Should have 2 original headers plus 1 canary header")

		// Check for all three headers
		hasHostHeader := false
		hasUserAgentHeader := false
		hasCanaryHeader := false
		for _, h := range headers {
			if string(h.Name) == "Host" {
				hasHostHeader = true
			}
			if string(h.Name) == "User-Agent" {
				hasUserAgentHeader = true
			}
			if string(h.Name) == canaryHeaderName {
				hasCanaryHeader = true
			}
		}
		assert.True(t, hasHostHeader, "Original Host header should be preserved")
		assert.True(t, hasUserAgentHeader, "Original User-Agent header should be preserved")
		assert.True(t, hasCanaryHeader, "Canary header should be added")
	} else {
		t.Fatal("Managed route should have at least one match with headers")
	}
}

// TestSetGRPCHeaderRouteWithMethodAndHeaders verifies that when adding canary header-based routing
// to a GRPCRoute that already has both gRPC method match criteria (service/method) and header match
// criteria, the plugin preserves the method specification and merges the headers appropriately. This
// ensures method-specific gRPC routing with header conditions continues to work during canary deployments.
func TestSetGRPCHeaderRouteWithMethodAndHeaders(t *testing.T) {
	// Create GRPCRoute with method match and header matches
	exactType := gatewayv1.GRPCHeaderMatchExact
	existingHeaders := []gatewayv1.GRPCHeaderMatch{
		{
			Type:  &exactType,
			Name:  "Host",
			Value: "example.com",
		},
	}
	methodMatchType := gatewayv1.GRPCMethodMatchExact
	service := "my.service.v1.MyService"
	method := "GetUser"
	grpcMethod := &gatewayv1.GRPCMethodMatch{
		Type:    &methodMatchType,
		Service: &service,
		Method:  &method,
	}
	grpcRoute := createGRPCRouteWithMatches(mocks.GRPCRouteName, existingHeaders, grpcMethod)

	// Setup plugin
	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(grpcRoute),
	}

	// Setup canary header
	canaryHeaderName := "X-Canary"
	canaryHeaderValue := "true"
	headerMatch := v1alpha1.StringMatch{
		Exact: canaryHeaderValue,
	}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{
				HeaderName:  canaryHeaderName,
				HeaderValue: &headerMatch,
			},
		},
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		GRPCRoute: mocks.GRPCRouteName,
	})

	// Call SetHeaderRoute
	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedGRPC.Spec.Rules[1].Name))

	// Verify that managed route (index 1) includes method AND all headers (original + canary)
	managedRouteMatches := updatedGRPC.Spec.Rules[1].Matches
	assert.NotEmpty(t, managedRouteMatches, "Managed route should have matches")

	// Verify method and headers are both preserved
	if len(managedRouteMatches) > 0 {
		match := managedRouteMatches[0]

		// Check method
		assert.NotNil(t, match.Method, "Method should be preserved")
		if match.Method != nil {
			assert.NotNil(t, match.Method.Service, "Service should be preserved")
			if match.Method.Service != nil {
				assert.Equal(t, service, *match.Method.Service)
			}
			assert.NotNil(t, match.Method.Method, "Method name should be preserved")
			if match.Method.Method != nil {
				assert.Equal(t, method, *match.Method.Method)
			}
		}

		// Check headers (should have both original and canary)
		assert.NotEmpty(t, match.Headers, "Headers should be present")
		if len(match.Headers) > 0 {
			assert.Len(t, match.Headers, 2, "Should have original Host header and canary header")
			hasOriginalHeader := false
			hasCanaryHeader := false
			for _, h := range match.Headers {
				if string(h.Name) == "Host" {
					hasOriginalHeader = true
				}
				if string(h.Name) == canaryHeaderName {
					hasCanaryHeader = true
				}
			}
			assert.True(t, hasOriginalHeader, "Original Host header should be preserved")
			assert.True(t, hasCanaryHeader, "Canary header should be added")
		}
	} else {
		t.Fatal("Managed route should have at least one match")
	}
}

// TestSetHTTPHeaderRouteNoDuplicateOnRepeatedCall verifies that calling SetHeaderRoute multiple
// times for the same managed route name does not create duplicate rules in the HTTPRoute.
// This covers the bug reported in issue #151 where rapid consecutive deployments caused
// orphaned duplicate header-based routing rules.
func TestSetHTTPHeaderRouteNoDuplicateOnRepeatedCall(t *testing.T) {
	httpRoute := mocks.CreateHTTPRouteWithLabels(mocks.HTTPRouteName, nil)

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}

	headerMatch := v1alpha1.StringMatch{Exact: "true"}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{
				HeaderName:  "X-Canary",
				HeaderValue: &headerMatch,
			},
		},
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	// First call — should add one managed rule (total: 2 rules)
	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedHTTP.Spec.Rules, 2, "first call should add exactly one managed rule")
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedHTTP.Spec.Rules[1].Name))

	// Second call with the same header route name — should update in place, not append
	err = rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedHTTP, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedHTTP.Spec.Rules, 2, "second call must not add a duplicate managed rule")
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedHTTP.Spec.Rules[1].Name))
}

// TestSetGRPCHeaderRouteNoDuplicateOnRepeatedCall verifies that calling SetHeaderRoute multiple
// times for the same managed route name does not create duplicate rules in the GRPCRoute.
func TestSetGRPCHeaderRouteNoDuplicateOnRepeatedCall(t *testing.T) {
	grpcRoute := mocks.CreateGRPCRouteWithLabels(mocks.GRPCRouteName, nil)

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(grpcRoute),
	}

	headerMatch := v1alpha1.StringMatch{Exact: "true"}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{
				HeaderName:  "X-Canary",
				HeaderValue: &headerMatch,
			},
		},
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		GRPCRoute: mocks.GRPCRouteName,
	})

	// First call — should add one managed rule (total: 2 rules)
	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedGRPC.Spec.Rules, 2, "first call should add exactly one managed rule")
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedGRPC.Spec.Rules[1].Name))

	// Second call with the same header route name — should update in place, not append
	err = rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())
	updatedGRPC, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedGRPC.Spec.Rules, 2, "second call must not add a duplicate managed rule")
	assert.Equal(t, mocks.ManagedRouteName, string(*updatedGRPC.Spec.Rules[1].Name))
}

// TestSetHTTPHeaderRouteTwoDistinctNamesAppendsBoth verifies that adding two managed header
// routes with different names results in both being appended (3 rules total: 1 base + 2 managed).
func TestSetHTTPHeaderRouteTwoDistinctNamesAppendsBoth(t *testing.T) {
	httpRoute := mocks.CreateHTTPRouteWithLabels(mocks.HTTPRouteName, nil)

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}

	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	firstMatch := v1alpha1.StringMatch{Exact: "true"}
	firstHeaderRouting := v1alpha1.SetHeaderRoute{
		Name: "header-route-one",
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "X-Canary", HeaderValue: &firstMatch},
		},
	}

	secondMatch := v1alpha1.StringMatch{Exact: "beta"}
	secondHeaderRouting := v1alpha1.SetHeaderRoute{
		Name: "header-route-two",
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "X-Version", HeaderValue: &secondMatch},
		},
	}

	// Add the first managed route
	err := rpcPluginImp.SetHeaderRoute(rollout, &firstHeaderRouting)
	assert.Empty(t, err.Error())
	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedHTTP.Spec.Rules, 2, "first call should add one managed rule")
	assert.Equal(t, "header-route-one", string(*updatedHTTP.Spec.Rules[1].Name))

	// Add a second managed route with a different name — must be appended, not replace the first
	err = rpcPluginImp.SetHeaderRoute(rollout, &secondHeaderRouting)
	assert.Empty(t, err.Error())
	updatedHTTP, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedHTTP.Spec.Rules, 3, "second distinct header route must be appended")
	assert.Equal(t, "header-route-one", string(*updatedHTTP.Spec.Rules[1].Name))
	assert.Equal(t, "header-route-two", string(*updatedHTTP.Spec.Rules[2].Name))
}

// TestSetGRPCHeaderRouteTwoDistinctNamesAppendsBoth verifies that adding two managed header
// routes with different names results in both being appended (3 rules total: 1 base + 2 managed).
func TestSetGRPCHeaderRouteTwoDistinctNamesAppendsBoth(t *testing.T) {
	grpcRoute := mocks.CreateGRPCRouteWithLabels(mocks.GRPCRouteName, nil)

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(grpcRoute),
	}

	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		GRPCRoute: mocks.GRPCRouteName,
	})

	firstMatch := v1alpha1.StringMatch{Exact: "true"}
	firstHeaderRouting := v1alpha1.SetHeaderRoute{
		Name: "header-route-one",
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "X-Canary", HeaderValue: &firstMatch},
		},
	}

	secondMatch := v1alpha1.StringMatch{Exact: "beta"}
	secondHeaderRouting := v1alpha1.SetHeaderRoute{
		Name: "header-route-two",
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "X-Version", HeaderValue: &secondMatch},
		},
	}

	// Add the first managed route
	err := rpcPluginImp.SetHeaderRoute(rollout, &firstHeaderRouting)
	assert.Empty(t, err.Error())
	updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedGRPC.Spec.Rules, 2, "first call should add one managed rule")
	assert.Equal(t, "header-route-one", string(*updatedGRPC.Spec.Rules[1].Name))

	// Add a second managed route with a different name — must be appended, not replace the first
	err = rpcPluginImp.SetHeaderRoute(rollout, &secondHeaderRouting)
	assert.Empty(t, err.Error())
	updatedGRPC, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedGRPC.Spec.Rules, 3, "second distinct header route must be appended")
	assert.Equal(t, "header-route-one", string(*updatedGRPC.Spec.Rules[1].Name))
	assert.Equal(t, "header-route-two", string(*updatedGRPC.Spec.Rules[2].Name))
}

// TestDisableHTTPHeaderRouteKeepsOtherManagedRoutes verifies that a setHeaderRoute step without
// match removes every rule created for the named route and leaves the other managed routes alone.
func TestDisableHTTPHeaderRouteKeepsOtherManagedRoutes(t *testing.T) {
	httpRoute := mocks.CreateHTTPRouteWithLabels(mocks.HTTPRouteName, nil)
	// A second weighted rule makes each header route produce two managed rules.
	httpRoute.Spec.Rules = append(httpRoute.Spec.Rules, *httpRoute.Spec.Rules[0].DeepCopy())

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}

	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})
	rollout.Spec.Strategy.Canary.TrafficRouting.ManagedRoutes = []v1alpha1.MangedRoutes{
		{Name: "header-route-one"},
		{Name: "header-route-two"},
	}

	ruleNames := func() []string {
		updated, err := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, err)
		names := []string{}
		for _, rule := range updated.Spec.Rules {
			if rule.Name != nil {
				names = append(names, string(*rule.Name))
			}
		}
		return names
	}

	for _, name := range []string{"header-route-one", "header-route-two"} {
		err := rpcPluginImp.SetHeaderRoute(rollout, &v1alpha1.SetHeaderRoute{
			Name: name,
			Match: []v1alpha1.HeaderRoutingMatch{
				{HeaderName: "X-Canary", HeaderValue: &v1alpha1.StringMatch{Exact: name}},
			},
		})
		require.Empty(t, err.Error())
	}
	require.Equal(t, []string{"header-route-one", "header-route-one-1", "header-route-two", "header-route-two-1"}, ruleNames())

	err := rpcPluginImp.SetHeaderRoute(rollout, &v1alpha1.SetHeaderRoute{Name: "header-route-one"})
	require.Empty(t, err.Error())
	assert.Equal(t, []string{"header-route-two", "header-route-two-1"}, ruleNames())

	err = rpcPluginImp.RemoveManagedRoutes(rollout)
	require.Empty(t, err.Error())
	assert.Empty(t, ruleNames())
}

// TestDisableGRPCHeaderRouteKeepsOtherManagedRoutes verifies that a setHeaderRoute step without
// match removes every rule created for the named route and leaves the other managed routes alone.
func TestDisableGRPCHeaderRouteKeepsOtherManagedRoutes(t *testing.T) {
	grpcRoute := mocks.CreateGRPCRouteWithLabels(mocks.GRPCRouteName, nil)
	// A second weighted rule makes each header route produce two managed rules.
	grpcRoute.Spec.Rules = append(grpcRoute.Spec.Rules, *grpcRoute.Spec.Rules[0].DeepCopy())

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(grpcRoute),
	}

	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		GRPCRoute: mocks.GRPCRouteName,
	})
	rollout.Spec.Strategy.Canary.TrafficRouting.ManagedRoutes = []v1alpha1.MangedRoutes{
		{Name: "header-route-one"},
		{Name: "header-route-two"},
	}

	ruleNames := func() []string {
		updated, err := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, err)
		names := []string{}
		for _, rule := range updated.Spec.Rules {
			if rule.Name != nil {
				names = append(names, string(*rule.Name))
			}
		}
		return names
	}

	for _, name := range []string{"header-route-one", "header-route-two"} {
		err := rpcPluginImp.SetHeaderRoute(rollout, &v1alpha1.SetHeaderRoute{
			Name: name,
			Match: []v1alpha1.HeaderRoutingMatch{
				{HeaderName: "X-Canary", HeaderValue: &v1alpha1.StringMatch{Exact: name}},
			},
		})
		require.Empty(t, err.Error())
	}
	require.Equal(t, []string{"header-route-one", "header-route-one-1", "header-route-two", "header-route-two-1"}, ruleNames())

	err := rpcPluginImp.SetHeaderRoute(rollout, &v1alpha1.SetHeaderRoute{Name: "header-route-one"})
	require.Empty(t, err.Error())
	assert.Equal(t, []string{"header-route-two", "header-route-two-1"}, ruleNames())

	err = rpcPluginImp.RemoveManagedRoutes(rollout)
	require.Empty(t, err.Error())
	assert.Empty(t, ruleNames())
}

// TestSetHTTPHeaderRouteSameHeaderNameDifferentValueAppendsBoth reproduces issue #215:
// two managed header routes that match on the *same* header name but different values
// must coexist as distinct rules, not overwrite each other.
func TestSetHTTPHeaderRouteSameHeaderNameDifferentValueAppendsBoth(t *testing.T) {
	httpRoute := mocks.CreateHTTPRouteWithLabels(mocks.HTTPRouteName, nil)

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}

	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	firstMatch := v1alpha1.StringMatch{Exact: "qa"}
	firstHeaderRouting := v1alpha1.SetHeaderRoute{
		Name: "canary-route-1",
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "user-group", HeaderValue: &firstMatch},
		},
	}

	secondMatch := v1alpha1.StringMatch{Exact: "internal"}
	secondHeaderRouting := v1alpha1.SetHeaderRoute{
		Name: "canary-route-2",
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "user-group", HeaderValue: &secondMatch},
		},
	}

	// Add the first managed route
	err := rpcPluginImp.SetHeaderRoute(rollout, &firstHeaderRouting)
	assert.Empty(t, err.Error())
	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedHTTP.Spec.Rules, 2, "first call should add one managed rule")
	assert.Equal(t, "canary-route-1", string(*updatedHTTP.Spec.Rules[1].Name))

	// Add a second managed route matching the same header name but a different value —
	// must be appended, not overwrite the first (issue #215).
	err = rpcPluginImp.SetHeaderRoute(rollout, &secondHeaderRouting)
	assert.Empty(t, err.Error())
	updatedHTTP, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedHTTP.Spec.Rules, 3, "second route sharing the header name must be appended, not replace the first")
	assert.Equal(t, "canary-route-1", string(*updatedHTTP.Spec.Rules[1].Name))
	assert.Equal(t, "canary-route-2", string(*updatedHTTP.Spec.Rules[2].Name))
}

// TestSetGRPCHeaderRouteSameHeaderNameDifferentValueAppendsBoth is the GRPCRoute equivalent
// of TestSetHTTPHeaderRouteSameHeaderNameDifferentValueAppendsBoth for issue #215.
func TestSetGRPCHeaderRouteSameHeaderNameDifferentValueAppendsBoth(t *testing.T) {
	grpcRoute := mocks.CreateGRPCRouteWithLabels(mocks.GRPCRouteName, nil)

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(grpcRoute),
	}

	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		GRPCRoute: mocks.GRPCRouteName,
	})

	firstMatch := v1alpha1.StringMatch{Exact: "qa"}
	firstHeaderRouting := v1alpha1.SetHeaderRoute{
		Name: "canary-route-1",
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "user-group", HeaderValue: &firstMatch},
		},
	}

	secondMatch := v1alpha1.StringMatch{Exact: "internal"}
	secondHeaderRouting := v1alpha1.SetHeaderRoute{
		Name: "canary-route-2",
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "user-group", HeaderValue: &secondMatch},
		},
	}

	// Add the first managed route
	err := rpcPluginImp.SetHeaderRoute(rollout, &firstHeaderRouting)
	assert.Empty(t, err.Error())
	updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedGRPC.Spec.Rules, 2, "first call should add one managed rule")
	assert.Equal(t, "canary-route-1", string(*updatedGRPC.Spec.Rules[1].Name))

	// Add a second managed route matching the same header name but a different value —
	// must be appended, not overwrite the first (issue #215).
	err = rpcPluginImp.SetHeaderRoute(rollout, &secondHeaderRouting)
	assert.Empty(t, err.Error())
	updatedGRPC, getErr = rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	assert.Len(t, updatedGRPC.Spec.Rules, 3, "second route sharing the header name must be appended, not replace the first")
	assert.Equal(t, "canary-route-1", string(*updatedGRPC.Spec.Rules[1].Name))
	assert.Equal(t, "canary-route-2", string(*updatedGRPC.Spec.Rules[2].Name))
}

// TestGetRouteRuleOnlyReturnsRuleWithAllBackends verifies that getRouteRule only returns
// a route rule when ALL requested backends are present. This is a regression test for the
// bug where getRouteRule would return the first rule with any matching backend, even if
// not all backends were found.
//
// Bug scenario: When searching for a rule with both "canary" and "stable" backends,
// getRouteRule would incorrectly return a header route (which only has "canary" backend)
// if it appeared first in the rules list.
func TestGetRouteRuleOnlyReturnsRuleWithAllBackends(t *testing.T) {
	// Create a route with two rules:
	// 1. Header route with only canary backend (managed route)
	// 2. Main route with both canary and stable backends
	canaryName := gatewayv1.SectionName("header-route")
	weight30 := int32(30)
	weight70 := int32(70)

	httpRoute := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-route",
			Namespace: "default",
		},
		Spec: gatewayv1.HTTPRouteSpec{
			Rules: []gatewayv1.HTTPRouteRule{
				// Header route: only canary backend (this should NOT be returned)
				{
					Name: &canaryName,
					Matches: []gatewayv1.HTTPRouteMatch{
						{
							Headers: []gatewayv1.HTTPHeaderMatch{
								{
									Name:  "X-Canary",
									Value: "true",
								},
							},
						},
					},
					BackendRefs: []gatewayv1.HTTPBackendRef{
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: "argo-rollouts-canary-service",
								},
							},
						},
					},
				},
				// Main route: both canary and stable backends (this SHOULD be returned)
				{
					BackendRefs: []gatewayv1.HTTPBackendRef{
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: "argo-rollouts-stable-service",
								},
								Weight: &weight70,
							},
						},
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: "argo-rollouts-canary-service",
								},
								Weight: &weight30,
							},
						},
					},
				},
			},
		},
	}

	httpRouteRuleList := HTTPRouteRuleList(httpRoute.Spec.Rules)

	// Test: Search for rule with both backends
	backendRefNameList := []string{"argo-rollouts-canary-service", "argo-rollouts-stable-service"}
	httpRouteRule, err := getRouteRule(httpRouteRuleList, backendRefNameList...)

	// Assert: Should find the main route (second rule), not the header route (first rule)
	require.NoError(t, err, "Should find a route with both backends")
	assert.NotNil(t, httpRouteRule, "Route rule should not be nil")
	assert.Len(t, httpRouteRule.BackendRefs, 2, "Should return rule with 2 backends")
	assert.Nil(t, httpRouteRule.Name, "Main route should not have a name (header routes have names)")

	// Verify it's the correct rule by checking backend weights
	var foundStable, foundCanary bool
	for _, ref := range httpRouteRule.BackendRefs {
		if ref.Name == "argo-rollouts-stable-service" {
			foundStable = true
			assert.Equal(t, int32(70), *ref.Weight)
		}
		if ref.Name == "argo-rollouts-canary-service" {
			foundCanary = true
			assert.Equal(t, int32(30), *ref.Weight)
		}
	}
	assert.True(t, foundStable, "Should have stable backend")
	assert.True(t, foundCanary, "Should have canary backend")
}

// TestSetWeightPreservesUnmanagedHTTPBackends verifies that SetWeight does not strip
// HTTPRoute backends that are not managed by the plugin (issue #203). An HTTPRoute
// with extra backends beyond stable and canary must retain all backends at every
// weight step — during the canary and after it completes.
func TestSetWeightPreservesUnmanagedHTTPBackends(t *testing.T) {
	const extraServiceName = "extra-pipeline-service"
	stableWeight := int32(100)
	canaryWeight := int32(0)
	extraWeight := int32(1)
	port := gatewayv1.PortNumber(80)

	httpRoute := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mocks.HTTPRouteName,
			Namespace: mocks.RolloutNamespace,
		},
		Spec: gatewayv1.HTTPRouteSpec{
			Rules: []gatewayv1.HTTPRouteRule{
				{
					BackendRefs: []gatewayv1.HTTPBackendRef{
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: mocks.StableServiceName,
									Port: &port,
								},
								Weight: &stableWeight,
							},
						},
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: mocks.CanaryServiceName,
									Port: &port,
								},
								Weight: &canaryWeight,
							},
						},
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: extraServiceName,
									Port: &port,
								},
								Weight: &extraWeight,
							},
						},
					},
				},
			},
		},
	}

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute, &mocks.GRPCRouteObj, &mocks.TCPPRouteObj, &mocks.TLSRouteObj),
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	rpcErr := rpcPluginImp.SetWeight(rollout, 30, []v1alpha1.WeightDestination{})
	assert.Empty(t, rpcErr.Error())

	updated, err := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, updated.Spec.Rules[0].BackendRefs, 3, "extra backend must not be stripped during canary")
	assert.Equal(t, int32(70), *updated.Spec.Rules[0].BackendRefs[0].Weight)
	assert.Equal(t, int32(30), *updated.Spec.Rules[0].BackendRefs[1].Weight)
	assert.Equal(t, gatewayv1.ObjectName(extraServiceName), updated.Spec.Rules[0].BackendRefs[2].Name)

	rpcErr = rpcPluginImp.SetWeight(rollout, 0, []v1alpha1.WeightDestination{})
	assert.Empty(t, rpcErr.Error())

	updated, err = rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Len(t, updated.Spec.Rules[0].BackendRefs, 3, "extra backend must not be stripped after rollout completes")
	assert.Equal(t, int32(0), *updated.Spec.Rules[0].BackendRefs[1].Weight)
	assert.Equal(t, gatewayv1.ObjectName(extraServiceName), updated.Spec.Rules[0].BackendRefs[2].Name)
}

// TestGetRouteRuleReturnsErrorWhenBackendNotFound verifies that getRouteRule returns
// an error when no rule contains all requested backends.
func TestGetRouteRuleReturnsErrorWhenBackendNotFound(t *testing.T) {
	// Create a route with only header routes (single backend each)
	canaryName := gatewayv1.SectionName("header-route")

	httpRoute := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-route",
			Namespace: "default",
		},
		Spec: gatewayv1.HTTPRouteSpec{
			Rules: []gatewayv1.HTTPRouteRule{
				{
					Name: &canaryName,
					BackendRefs: []gatewayv1.HTTPBackendRef{
						{
							BackendRef: gatewayv1.BackendRef{
								BackendObjectReference: gatewayv1.BackendObjectReference{
									Name: "argo-rollouts-canary-service",
								},
							},
						},
					},
				},
			},
		},
	}

	httpRouteRuleList := HTTPRouteRuleList(httpRoute.Spec.Rules)

	// Test: Search for rule with both backends (only canary exists)
	backendRefNameList := []string{"argo-rollouts-canary-service", "argo-rollouts-stable-service"}
	httpRouteRule, err := getRouteRule(httpRouteRuleList, backendRefNameList...)

	// Assert: Should return error because no rule has both backends
	require.Error(t, err, "Should return error when backend not found")
	assert.Nil(t, httpRouteRule, "Route rule should be nil on error")
	assert.Equal(t, BackendRefWasNotFoundInHTTPRouteError, err.Error())
}

// TestSetHTTPHeaderRouteMultiRuleHTTPRoute verifies that SetHeaderRoute injects one managed
// header rule per source rule on a multi-rule HTTPRoute (issue #207).
//
// A two-rule HTTPRoute with paths /a and /b should produce two managed header rules after
// SetHeaderRoute — one covering /a and one covering /b — so the canary header applies to the
// entire route, not just its first rule.
func TestSetHTTPHeaderRouteMultiRuleHTTPRoute(t *testing.T) {
	port := gatewayv1.PortNumber(80)
	stableWeight := int32(100)
	canaryWeight := int32(0)
	pathPrefixType := gatewayv1.PathMatchPathPrefix
	pathA := "/a"
	pathB := "/b"

	httpRoute := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mocks.HTTPRouteName,
			Namespace: mocks.RolloutNamespace,
		},
		Spec: gatewayv1.HTTPRouteSpec{
			Rules: []gatewayv1.HTTPRouteRule{
				{
					BackendRefs: []gatewayv1.HTTPBackendRef{
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.StableServiceName, Port: &port}, Weight: &stableWeight}},
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.CanaryServiceName, Port: &port}, Weight: &canaryWeight}},
					},
					Matches: []gatewayv1.HTTPRouteMatch{{Path: &gatewayv1.HTTPPathMatch{Type: &pathPrefixType, Value: &pathA}}},
				},
				{
					BackendRefs: []gatewayv1.HTTPBackendRef{
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.StableServiceName, Port: &port}, Weight: &stableWeight}},
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.CanaryServiceName, Port: &port}, Weight: &canaryWeight}},
					},
					Matches: []gatewayv1.HTTPRouteMatch{{Path: &gatewayv1.HTTPPathMatch{Type: &pathPrefixType, Value: &pathB}}},
				},
			},
		},
	}

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	exactMatch := v1alpha1.StringMatch{Exact: "v2"}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "X-Version", HeaderValue: &exactMatch},
		},
	}

	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())

	updated, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)

	// Expect 4 rules: 2 original source rules + 1 managed header rule per source rule.
	assert.Len(t, updated.Spec.Rules, 4, "expected one managed header rule per source rule (2 source + 2 managed = 4 total)")

	// Managed rules are identified by name: index 0 gets the bare managed name,
	// subsequent rules get managedName-N (Gateway API requires unique names per route).
	managedRules := []gatewayv1.HTTPRouteRule{}
	for _, rule := range updated.Spec.Rules {
		if rule.Name != nil && strings.HasPrefix(string(*rule.Name), mocks.ManagedRouteName) {
			managedRules = append(managedRules, rule)
		}
	}
	assert.Len(t, managedRules, 2, "expected two managed header rules (one per source path)")

	// Each managed rule must carry the canary header and preserve its source path prefix.
	paths := map[string]bool{}
	for _, rule := range managedRules {
		require.Len(t, rule.BackendRefs, 1, "managed rule must have exactly one (canary) backend ref")
		assert.Equal(t, gatewayv1.ObjectName(mocks.CanaryServiceName), rule.BackendRefs[0].Name)
		require.NotEmpty(t, rule.Matches)
		require.NotNil(t, rule.Matches[0].Path)
		paths[*rule.Matches[0].Path.Value] = true
		hasCanaryHeader := false
		for _, h := range rule.Matches[0].Headers {
			if string(h.Name) == "X-Version" && h.Value == "v2" {
				hasCanaryHeader = true
			}
		}
		assert.True(t, hasCanaryHeader, "managed rule for path %s must carry the canary header", *rule.Matches[0].Path.Value)
	}
	assert.True(t, paths["/a"], "expected a managed header rule covering path /a")
	assert.True(t, paths["/b"], "expected a managed header rule covering path /b")
}

// TestSetGRPCHeaderRouteMultiRuleGRPCRoute verifies that SetHeaderRoute injects one managed
// header rule per source rule on a multi-rule GRPCRoute (issue #207).
//
// A two-rule GRPCRoute with different gRPC methods should produce two managed header rules —
// one per method — so the canary header applies to the entire route, not just its first rule.
func TestSetGRPCHeaderRouteMultiRuleGRPCRoute(t *testing.T) {
	port := gatewayv1.PortNumber(80)
	stableWeight := int32(100)
	canaryWeight := int32(0)
	methodMatchType := gatewayv1.GRPCMethodMatchExact
	serviceA := "svc.Service"
	methodA := "MethodA"
	serviceB := "svc.Service"
	methodB := "MethodB"

	grpcRoute := &gatewayv1.GRPCRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mocks.GRPCRouteName,
			Namespace: mocks.RolloutNamespace,
		},
		Spec: gatewayv1.GRPCRouteSpec{
			Rules: []gatewayv1.GRPCRouteRule{
				{
					BackendRefs: []gatewayv1.GRPCBackendRef{
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.StableServiceName, Port: &port}, Weight: &stableWeight}},
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.CanaryServiceName, Port: &port}, Weight: &canaryWeight}},
					},
					Matches: []gatewayv1.GRPCRouteMatch{{Method: &gatewayv1.GRPCMethodMatch{Type: &methodMatchType, Service: &serviceA, Method: &methodA}}},
				},
				{
					BackendRefs: []gatewayv1.GRPCBackendRef{
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.StableServiceName, Port: &port}, Weight: &stableWeight}},
						{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.CanaryServiceName, Port: &port}, Weight: &canaryWeight}},
					},
					Matches: []gatewayv1.GRPCRouteMatch{{Method: &gatewayv1.GRPCMethodMatch{Type: &methodMatchType, Service: &serviceB, Method: &methodB}}},
				},
			},
		},
	}

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(grpcRoute),
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		GRPCRoute: mocks.GRPCRouteName,
	})

	exactMatch := v1alpha1.StringMatch{Exact: "v2"}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "X-Version", HeaderValue: &exactMatch},
		},
	}

	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	assert.Empty(t, err.Error())

	updated, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)

	// Expect 4 rules: 2 original source rules + 1 managed header rule per source rule.
	assert.Len(t, updated.Spec.Rules, 4, "expected one managed header rule per source rule (2 source + 2 managed = 4 total)")

	// Managed rules are identified by name: index 0 gets the bare managed name,
	// subsequent rules get managedName-N (Gateway API requires unique names per route).
	managedRules := []gatewayv1.GRPCRouteRule{}
	for _, rule := range updated.Spec.Rules {
		if rule.Name != nil && strings.HasPrefix(string(*rule.Name), mocks.ManagedRouteName) {
			managedRules = append(managedRules, rule)
		}
	}
	assert.Len(t, managedRules, 2, "expected two managed header rules (one per source method)")

	// Each managed rule must carry the canary header and preserve its source method.
	methods := map[string]bool{}
	for _, rule := range managedRules {
		require.Len(t, rule.BackendRefs, 1, "managed rule must have exactly one (canary) backend ref")
		assert.Equal(t, gatewayv1.ObjectName(mocks.CanaryServiceName), rule.BackendRefs[0].Name)
		require.NotEmpty(t, rule.Matches)
		require.NotNil(t, rule.Matches[0].Method)
		require.NotNil(t, rule.Matches[0].Method.Method)
		methods[*rule.Matches[0].Method.Method] = true
		hasCanaryHeader := false
		for _, h := range rule.Matches[0].Headers {
			if string(h.Name) == "X-Version" && h.Value == "v2" {
				hasCanaryHeader = true
			}
		}
		assert.True(t, hasCanaryHeader, "managed rule for method %s must carry the canary header", *rule.Matches[0].Method.Method)
	}
	assert.True(t, methods["MethodA"], "expected a managed header rule covering MethodA")
	assert.True(t, methods["MethodB"], "expected a managed header rule covering MethodB")
}

// TestSetWeightPreservesUnmanagedUserRule reproduces issue #217:
// https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/issues/217
//
// A user-defined HTTPRoute rule that isn't in managedRoutes but happens to send all of its
// traffic to the canary service via a single BackendRef (e.g. a manual query-param-based
// canary rule) must be left completely untouched by SetWeight: neither removed nor have its
// BackendRef weight rewritten. SetWeight is exercised here (rather than calling
// RemoveManagedRoutes directly) because it's the RPC method invoked on every reconcile —
// including plain weight-based canaries with no header routing at all — so it's the entry
// point that actually needs to guard against touching rules it doesn't own.
func TestSetWeightPreservesUnmanagedUserRule(t *testing.T) {
	httpRoute := mocks.CreateHTTPRouteWithLabels(mocks.HTTPRouteName, nil)

	userRuleName := gatewayv1.SectionName("query-param-canary")
	userQueryParamType := gatewayv1.QueryParamMatchExact
	userPathMatchType := gatewayv1.PathMatchPathPrefix
	userPathMatchValue := "/"
	userPort := gatewayv1.PortNumber(80)
	userWeight := int32(100)
	httpRoute.Spec.Rules = append(httpRoute.Spec.Rules, gatewayv1.HTTPRouteRule{
		Name: &userRuleName,
		Matches: []gatewayv1.HTTPRouteMatch{
			{
				Path: &gatewayv1.HTTPPathMatch{
					Type:  &userPathMatchType,
					Value: &userPathMatchValue,
				},
				QueryParams: []gatewayv1.HTTPQueryParamMatch{
					{
						Type:  &userQueryParamType,
						Name:  "canary",
						Value: "true",
					},
				},
			},
		},
		BackendRefs: []gatewayv1.HTTPBackendRef{
			{
				BackendRef: gatewayv1.BackendRef{
					BackendObjectReference: gatewayv1.BackendObjectReference{
						Name: mocks.CanaryServiceName,
						Port: &userPort,
					},
					Weight: &userWeight,
				},
			},
		},
	})

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	err := rpcPluginImp.SetWeight(rollout, 30, []v1alpha1.WeightDestination{})
	assert.Empty(t, err.Error())

	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	require.Len(t, updatedHTTP.Spec.Rules, 2, "SetWeight must not remove the user-defined query-param-canary rule")

	var userRule *gatewayv1.HTTPRouteRule
	for i := range updatedHTTP.Spec.Rules {
		if updatedHTTP.Spec.Rules[i].Name != nil && string(*updatedHTTP.Spec.Rules[i].Name) == "query-param-canary" {
			userRule = &updatedHTTP.Spec.Rules[i]
		}
	}
	require.NotNil(t, userRule, "query-param-canary rule must still be present")
	require.Len(t, userRule.BackendRefs, 1)
	require.NotNil(t, userRule.BackendRefs[0].Weight)
	assert.Equal(t, int32(100), *userRule.BackendRefs[0].Weight, "SetWeight must not rewrite the weight of a user-defined rule that isn't part of managedRoutes")
}

// TestSetWeightPreservesUnmanagedRuleWithExtraBackendRef covers a case the old
// "single BackendRef pointing at the canary service" structural fallback could never protect:
// a user-defined rule with a canary BackendRef *plus* an unrelated third BackendRef (e.g. a
// mirror/logging service), and no stable BackendRef at all. Since this plugin now only weights
// rules containing BOTH the canary and stable BackendRefs, such a rule must be left untouched
// regardless of how many BackendRefs it has.
func TestSetWeightPreservesUnmanagedRuleWithExtraBackendRef(t *testing.T) {
	httpRoute := mocks.CreateHTTPRouteWithLabels(mocks.HTTPRouteName, nil)

	userRuleName := gatewayv1.SectionName("canary-with-mirror")
	userPort := gatewayv1.PortNumber(80)
	canaryWeight := int32(100)
	mirrorWeight := int32(0)
	httpRoute.Spec.Rules = append(httpRoute.Spec.Rules, gatewayv1.HTTPRouteRule{
		Name: &userRuleName,
		BackendRefs: []gatewayv1.HTTPBackendRef{
			{
				BackendRef: gatewayv1.BackendRef{
					BackendObjectReference: gatewayv1.BackendObjectReference{
						Name: mocks.CanaryServiceName,
						Port: &userPort,
					},
					Weight: &canaryWeight,
				},
			},
			{
				BackendRef: gatewayv1.BackendRef{
					BackendObjectReference: gatewayv1.BackendObjectReference{
						Name: "mirror-service",
						Port: &userPort,
					},
					Weight: &mirrorWeight,
				},
			},
		},
	})

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	err := rpcPluginImp.SetWeight(rollout, 30, []v1alpha1.WeightDestination{})
	assert.Empty(t, err.Error())

	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	require.Len(t, updatedHTTP.Spec.Rules, 2, "SetWeight must not remove the user-defined canary-with-mirror rule")

	var userRule *gatewayv1.HTTPRouteRule
	for i := range updatedHTTP.Spec.Rules {
		if updatedHTTP.Spec.Rules[i].Name != nil && string(*updatedHTTP.Spec.Rules[i].Name) == "canary-with-mirror" {
			userRule = &updatedHTTP.Spec.Rules[i]
		}
	}
	require.NotNil(t, userRule, "canary-with-mirror rule must still be present")
	require.Len(t, userRule.BackendRefs, 2)
	require.NotNil(t, userRule.BackendRefs[0].Weight)
	assert.Equal(t, int32(100), *userRule.BackendRefs[0].Weight, "SetWeight must not rewrite the canary BackendRef's weight in a rule that lacks a stable BackendRef")
	require.NotNil(t, userRule.BackendRefs[1].Weight)
	assert.Equal(t, int32(0), *userRule.BackendRefs[1].Weight, "SetWeight must not touch the unrelated mirror BackendRef")
}

// TestSetHTTPHeaderRouteSameHeaderNameDifferentValuesCoexist reproduces issue #215:
// https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/issues/215
//
// Two SetHeaderRoute calls using the same header name but different values and different
// managed route Names must both coexist as separate rules. Matching solely by header name
// (as the old structural fallback effectively did, since it only compared header names, not
// values) would cause the second call to wrongly recognize the first managed rule as "the same
// managed rule" and delete it.
func TestSetHTTPHeaderRouteSameHeaderNameDifferentValuesCoexist(t *testing.T) {
	httpRoute := mocks.CreateHTTPRouteWithLabels(mocks.HTTPRouteName, nil)

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})

	qaMatch := v1alpha1.StringMatch{Exact: "qa"}
	firstHeaderRouting := v1alpha1.SetHeaderRoute{
		Name: "canary-route-1",
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "user-group", HeaderValue: &qaMatch},
		},
	}

	internalMatch := v1alpha1.StringMatch{Exact: "internal"}
	secondHeaderRouting := v1alpha1.SetHeaderRoute{
		Name: "canary-route-2",
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "user-group", HeaderValue: &internalMatch},
		},
	}

	err := rpcPluginImp.SetHeaderRoute(rollout, &firstHeaderRouting)
	assert.Empty(t, err.Error())

	err = rpcPluginImp.SetHeaderRoute(rollout, &secondHeaderRouting)
	assert.Empty(t, err.Error())

	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	require.Len(t, updatedHTTP.Spec.Rules, 3, "both managed routes must coexist alongside the base weighted rule")

	rulesByName := map[string]gatewayv1.HTTPRouteRule{}
	for _, rule := range updatedHTTP.Spec.Rules {
		if rule.Name != nil {
			rulesByName[string(*rule.Name)] = rule
		}
	}

	route1, ok := rulesByName["canary-route-1"]
	require.True(t, ok, "canary-route-1 must not have been removed by the second SetHeaderRoute call")
	require.Len(t, route1.Matches, 1)
	require.Len(t, route1.Matches[0].Headers, 1)
	assert.Equal(t, "qa", route1.Matches[0].Headers[0].Value)

	route2, ok := rulesByName["canary-route-2"]
	require.True(t, ok, "canary-route-2 must be present")
	require.Len(t, route2.Matches, 1)
	require.Len(t, route2.Matches[0].Headers, 1)
	assert.Equal(t, "internal", route2.Matches[0].Headers[0].Value)
}

// TestSetRouteWeightSkipsUnchangedUpdate reproduces issue #230:
// https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/issues/230
func TestSetRouteWeightSkipsUnchangedUpdate(t *testing.T) {
	tests := []struct {
		name     string
		route    runtime.Object
		config   *GatewayAPITrafficRouting
		resource string
	}{
		{
			name:     "HTTPRoute",
			route:    mocks.CreateHTTPRouteWithLabels(mocks.HTTPRouteName, nil),
			config:   &GatewayAPITrafficRouting{Namespace: mocks.RolloutNamespace, HTTPRoute: mocks.HTTPRouteName},
			resource: "httproutes",
		},
		{
			name:     "GRPCRoute",
			route:    mocks.CreateGRPCRouteWithLabels(mocks.GRPCRouteName, nil),
			config:   &GatewayAPITrafficRouting{Namespace: mocks.RolloutNamespace, GRPCRoute: mocks.GRPCRouteName},
			resource: "grpcroutes",
		},
		{
			name:     "TCPRoute",
			route:    mocks.CreateTCPRouteWithLabels(mocks.TCPRouteName, nil),
			config:   &GatewayAPITrafficRouting{Namespace: mocks.RolloutNamespace, TCPRoute: mocks.TCPRouteName},
			resource: "tcproutes",
		},
		{
			name:     "TLSRoute",
			route:    mocks.CreateTLSRouteWithLabels(mocks.TLSRouteName, nil),
			config:   &GatewayAPITrafficRouting{Namespace: mocks.RolloutNamespace, TLSRoute: mocks.TLSRouteName},
			resource: "tlsroutes",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gatewayClient := gwFake.NewSimpleClientset(tt.route)
			rpcPluginImp := &RpcPlugin{
				LogCtx:              utils.SetupLog("text"),
				GatewayAPIClientset: gatewayClient,
			}
			rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, tt.config)

			err := rpcPluginImp.SetWeight(rollout, 30, []v1alpha1.WeightDestination{})
			require.Empty(t, err.Error())

			countUpdates := func() int {
				updates := 0
				for _, action := range gatewayClient.Actions() {
					if action.GetVerb() == "update" && action.GetResource().Resource == tt.resource {
						updates++
					}
				}
				return updates
			}
			require.Equal(t, 1, countUpdates(), "the initial weight and label change must update the %s", tt.name)

			err = rpcPluginImp.SetWeight(rollout, 30, []v1alpha1.WeightDestination{})
			require.Empty(t, err.Error())
			require.Equal(t, 1, countUpdates(), "an unchanged desired state must not update the %s again", tt.name)
		})
	}
}

func TestSetRouteWeightUpdatesChangedLabelWhenWeightsAreUnchanged(t *testing.T) {
	stableWeight := int32(70)
	canaryWeight := int32(30)

	httpRoute := mocks.CreateHTTPRouteWithLabels(mocks.HTTPRouteName, nil)
	httpRoute.Spec.Rules[0].BackendRefs[0].Weight = &stableWeight
	httpRoute.Spec.Rules[0].BackendRefs[1].Weight = &canaryWeight
	grpcRoute := mocks.CreateGRPCRouteWithLabels(mocks.GRPCRouteName, nil)
	grpcRoute.Spec.Rules[0].BackendRefs[0].Weight = &stableWeight
	grpcRoute.Spec.Rules[0].BackendRefs[1].Weight = &canaryWeight
	tcpRoute := mocks.CreateTCPRouteWithLabels(mocks.TCPRouteName, nil)
	tcpRoute.Spec.Rules[0].BackendRefs[0].Weight = &stableWeight
	tcpRoute.Spec.Rules[0].BackendRefs[1].Weight = &canaryWeight
	tlsRoute := mocks.CreateTLSRouteWithLabels(mocks.TLSRouteName, nil)
	tlsRoute.Spec.Rules[0].BackendRefs[0].Weight = &stableWeight
	tlsRoute.Spec.Rules[0].BackendRefs[1].Weight = &canaryWeight

	tests := []struct {
		name     string
		route    runtime.Object
		config   *GatewayAPITrafficRouting
		resource string
	}{
		{
			name:     "HTTPRoute",
			route:    httpRoute,
			config:   &GatewayAPITrafficRouting{Namespace: mocks.RolloutNamespace, HTTPRoute: mocks.HTTPRouteName},
			resource: "httproutes",
		},
		{
			name:     "GRPCRoute",
			route:    grpcRoute,
			config:   &GatewayAPITrafficRouting{Namespace: mocks.RolloutNamespace, GRPCRoute: mocks.GRPCRouteName},
			resource: "grpcroutes",
		},
		{
			name:     "TCPRoute",
			route:    tcpRoute,
			config:   &GatewayAPITrafficRouting{Namespace: mocks.RolloutNamespace, TCPRoute: mocks.TCPRouteName},
			resource: "tcproutes",
		},
		{
			name:     "TLSRoute",
			route:    tlsRoute,
			config:   &GatewayAPITrafficRouting{Namespace: mocks.RolloutNamespace, TLSRoute: mocks.TLSRouteName},
			resource: "tlsroutes",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gatewayClient := gwFake.NewSimpleClientset(tt.route)
			rpcPluginImp := &RpcPlugin{
				LogCtx:              utils.SetupLog("text"),
				GatewayAPIClientset: gatewayClient,
			}
			rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, tt.config)

			err := rpcPluginImp.SetWeight(rollout, 30, []v1alpha1.WeightDestination{})
			require.Empty(t, err.Error())

			updates := 0
			var updatedRoute runtime.Object
			for _, action := range gatewayClient.Actions() {
				if action.GetVerb() == "update" && action.GetResource().Resource == tt.resource {
					updates++
					updateAction, ok := action.(k8stesting.UpdateAction)
					require.True(t, ok)
					updatedRoute = updateAction.GetObject()
				}
			}
			require.Equal(t, 1, updates, "a changed in-progress label must update the %s", tt.name)

			accessor, accessorErr := apimeta.Accessor(updatedRoute)
			require.NoError(t, accessorErr)
			require.Equal(t, defaults.InProgressLabelValue, accessor.GetLabels()[defaults.InProgressLabelKey])
		})
	}
}

// newPingPongRollout creates a Rollout configured with PingPong (no canaryService/stableService).
func newPingPongRollout(pingService, pongService string, config *GatewayAPITrafficRouting) *v1alpha1.Rollout {
	encodedConfig, err := json.Marshal(config)
	if err != nil {
		log.Fatal(err)
	}
	return &v1alpha1.Rollout{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "rollout",
			Namespace: mocks.RolloutNamespace,
		},
		Spec: v1alpha1.RolloutSpec{
			Strategy: v1alpha1.RolloutStrategy{
				Canary: &v1alpha1.CanaryStrategy{
					PingPong: &v1alpha1.PingPongSpec{
						PingService: pingService,
						PongService: pongService,
					},
					TrafficRouting: &v1alpha1.RolloutTrafficRouting{
						Plugins: map[string]json.RawMessage{
							PluginName: encodedConfig,
						},
					},
				},
			},
		},
		Status: v1alpha1.RolloutStatus{
			Canary: v1alpha1.CanaryStatus{},
		},
	}
}

func TestSetHTTPRouteWeightPingPong(t *testing.T) {
	var desiredWeight int32 = 30

	t.Run("StablePing", func(t *testing.T) {
		httpRoute := mocks.CreateHTTPRouteWithPingPong(mocks.HTTPRouteName)
		rpcPluginImp := &RpcPlugin{
			LogCtx:              utils.SetupLog("text"),
			GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
		}
		rollout := newPingPongRollout(mocks.PingServiceName, mocks.PongServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			HTTPRoute: mocks.HTTPRouteName,
		})
		rollout.Status.Canary.StablePingPong = v1alpha1.PPPing

		rpcErr := rpcPluginImp.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})
		assert.Empty(t, rpcErr.Error())

		updated, err := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PingServiceName), updated.Spec.Rules[0].BackendRefs[0].Name)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PongServiceName), updated.Spec.Rules[0].BackendRefs[1].Name)
		// ping is stable → restWeight; pong is canary → desiredWeight
		assert.Equal(t, 100-desiredWeight, *updated.Spec.Rules[0].BackendRefs[0].Weight)
		assert.Equal(t, desiredWeight, *updated.Spec.Rules[0].BackendRefs[1].Weight)
	})

	t.Run("StablePong", func(t *testing.T) {
		httpRoute := mocks.CreateHTTPRouteWithPingPong(mocks.HTTPRouteName)
		rpcPluginImp := &RpcPlugin{
			LogCtx:              utils.SetupLog("text"),
			GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
		}
		rollout := newPingPongRollout(mocks.PingServiceName, mocks.PongServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			HTTPRoute: mocks.HTTPRouteName,
		})
		rollout.Status.Canary.StablePingPong = v1alpha1.PPPong

		rpcErr := rpcPluginImp.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})
		assert.Empty(t, rpcErr.Error())

		updated, err := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PingServiceName), updated.Spec.Rules[0].BackendRefs[0].Name)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PongServiceName), updated.Spec.Rules[0].BackendRefs[1].Name)
		// pong is stable → restWeight; ping is canary → desiredWeight
		assert.Equal(t, desiredWeight, *updated.Spec.Rules[0].BackendRefs[0].Weight)
		assert.Equal(t, 100-desiredWeight, *updated.Spec.Rules[0].BackendRefs[1].Weight)
	})
}

func TestSetGRPCRouteWeightPingPong(t *testing.T) {
	var desiredWeight int32 = 30

	t.Run("StablePing", func(t *testing.T) {
		grpcRoute := mocks.CreateGRPCRouteWithPingPong(mocks.GRPCRouteName)
		rpcPluginImp := &RpcPlugin{
			LogCtx:              utils.SetupLog("text"),
			GatewayAPIClientset: gwFake.NewSimpleClientset(grpcRoute),
		}
		rollout := newPingPongRollout(mocks.PingServiceName, mocks.PongServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			GRPCRoute: mocks.GRPCRouteName,
		})
		rollout.Status.Canary.StablePingPong = v1alpha1.PPPing

		rpcErr := rpcPluginImp.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})
		assert.Empty(t, rpcErr.Error())

		updated, err := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PingServiceName), updated.Spec.Rules[0].BackendRefs[0].Name)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PongServiceName), updated.Spec.Rules[0].BackendRefs[1].Name)
		// ping is stable → restWeight; pong is canary → desiredWeight
		assert.Equal(t, 100-desiredWeight, *updated.Spec.Rules[0].BackendRefs[0].Weight)
		assert.Equal(t, desiredWeight, *updated.Spec.Rules[0].BackendRefs[1].Weight)
	})

	t.Run("StablePong", func(t *testing.T) {
		grpcRoute := mocks.CreateGRPCRouteWithPingPong(mocks.GRPCRouteName)
		rpcPluginImp := &RpcPlugin{
			LogCtx:              utils.SetupLog("text"),
			GatewayAPIClientset: gwFake.NewSimpleClientset(grpcRoute),
		}
		rollout := newPingPongRollout(mocks.PingServiceName, mocks.PongServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			GRPCRoute: mocks.GRPCRouteName,
		})
		rollout.Status.Canary.StablePingPong = v1alpha1.PPPong

		rpcErr := rpcPluginImp.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})
		assert.Empty(t, rpcErr.Error())

		updated, err := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PingServiceName), updated.Spec.Rules[0].BackendRefs[0].Name)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PongServiceName), updated.Spec.Rules[0].BackendRefs[1].Name)
		// pong is stable → restWeight; ping is canary → desiredWeight
		assert.Equal(t, desiredWeight, *updated.Spec.Rules[0].BackendRefs[0].Weight)
		assert.Equal(t, 100-desiredWeight, *updated.Spec.Rules[0].BackendRefs[1].Weight)
	})
}

func TestSetTCPRouteWeightPingPong(t *testing.T) {
	var desiredWeight int32 = 30

	t.Run("StablePing", func(t *testing.T) {
		tcpRoute := mocks.CreateTCPRouteWithPingPong(mocks.TCPRouteName)
		rpcPluginImp := &RpcPlugin{
			LogCtx:              utils.SetupLog("text"),
			GatewayAPIClientset: gwFake.NewSimpleClientset(tcpRoute),
		}
		rollout := newPingPongRollout(mocks.PingServiceName, mocks.PongServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			TCPRoute:  mocks.TCPRouteName,
		})
		rollout.Status.Canary.StablePingPong = v1alpha1.PPPing

		rpcErr := rpcPluginImp.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})
		assert.Empty(t, rpcErr.Error())

		updated, err := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TCPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TCPRouteName, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PingServiceName), updated.Spec.Rules[0].BackendRefs[0].Name)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PongServiceName), updated.Spec.Rules[0].BackendRefs[1].Name)
		// ping is stable → restWeight; pong is canary → desiredWeight
		assert.Equal(t, 100-desiredWeight, *updated.Spec.Rules[0].BackendRefs[0].Weight)
		assert.Equal(t, desiredWeight, *updated.Spec.Rules[0].BackendRefs[1].Weight)
	})

	t.Run("StablePong", func(t *testing.T) {
		tcpRoute := mocks.CreateTCPRouteWithPingPong(mocks.TCPRouteName)
		rpcPluginImp := &RpcPlugin{
			LogCtx:              utils.SetupLog("text"),
			GatewayAPIClientset: gwFake.NewSimpleClientset(tcpRoute),
		}
		rollout := newPingPongRollout(mocks.PingServiceName, mocks.PongServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			TCPRoute:  mocks.TCPRouteName,
		})
		rollout.Status.Canary.StablePingPong = v1alpha1.PPPong

		rpcErr := rpcPluginImp.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})
		assert.Empty(t, rpcErr.Error())

		updated, err := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TCPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TCPRouteName, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PingServiceName), updated.Spec.Rules[0].BackendRefs[0].Name)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PongServiceName), updated.Spec.Rules[0].BackendRefs[1].Name)
		// pong is stable → restWeight; ping is canary → desiredWeight
		assert.Equal(t, desiredWeight, *updated.Spec.Rules[0].BackendRefs[0].Weight)
		assert.Equal(t, 100-desiredWeight, *updated.Spec.Rules[0].BackendRefs[1].Weight)
	})
}

func TestSetTLSRouteWeightPingPong(t *testing.T) {
	var desiredWeight int32 = 30

	t.Run("StablePing", func(t *testing.T) {
		tlsRoute := mocks.CreateTLSRouteWithPingPong(mocks.TLSRouteName)
		rpcPluginImp := &RpcPlugin{
			LogCtx:              utils.SetupLog("text"),
			GatewayAPIClientset: gwFake.NewSimpleClientset(tlsRoute),
		}
		rollout := newPingPongRollout(mocks.PingServiceName, mocks.PongServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			TLSRoute:  mocks.TLSRouteName,
		})
		rollout.Status.Canary.StablePingPong = v1alpha1.PPPing

		rpcErr := rpcPluginImp.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})
		assert.Empty(t, rpcErr.Error())

		updated, err := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TLSRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TLSRouteName, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PingServiceName), updated.Spec.Rules[0].BackendRefs[0].Name)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PongServiceName), updated.Spec.Rules[0].BackendRefs[1].Name)
		// ping is stable → restWeight; pong is canary → desiredWeight
		assert.Equal(t, 100-desiredWeight, *updated.Spec.Rules[0].BackendRefs[0].Weight)
		assert.Equal(t, desiredWeight, *updated.Spec.Rules[0].BackendRefs[1].Weight)
	})

	t.Run("StablePong", func(t *testing.T) {
		tlsRoute := mocks.CreateTLSRouteWithPingPong(mocks.TLSRouteName)
		rpcPluginImp := &RpcPlugin{
			LogCtx:              utils.SetupLog("text"),
			GatewayAPIClientset: gwFake.NewSimpleClientset(tlsRoute),
		}
		rollout := newPingPongRollout(mocks.PingServiceName, mocks.PongServiceName, &GatewayAPITrafficRouting{
			Namespace: mocks.RolloutNamespace,
			TLSRoute:  mocks.TLSRouteName,
		})
		rollout.Status.Canary.StablePingPong = v1alpha1.PPPong

		rpcErr := rpcPluginImp.SetWeight(rollout, desiredWeight, []v1alpha1.WeightDestination{})
		assert.Empty(t, rpcErr.Error())

		updated, err := rpcPluginImp.GatewayAPIClientset.GatewayV1alpha2().TLSRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.TLSRouteName, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PingServiceName), updated.Spec.Rules[0].BackendRefs[0].Name)
		assert.Equal(t, gatewayv1.ObjectName(mocks.PongServiceName), updated.Spec.Rules[0].BackendRefs[1].Name)
		// pong is stable → restWeight; ping is canary → desiredWeight
		assert.Equal(t, desiredWeight, *updated.Spec.Rules[0].BackendRefs[0].Weight)
		assert.Equal(t, 100-desiredWeight, *updated.Spec.Rules[0].BackendRefs[1].Weight)
	})
}

// TestSetHTTPHeaderRouteCopiesAllSourceRuleFields locks in that the managed header rule is the
// source rule with only its name, matches and backendRefs changed (issue #242). Comparing the
// whole rule means any field that stops being copied (timeouts, retry, sessionPersistence, ...)
// fails this test, instead of surfacing later as a bug report.
func TestSetHTTPHeaderRouteCopiesAllSourceRuleFields(t *testing.T) {
	port := gatewayv1.PortNumber(80)
	stableWeight := int32(100)
	canaryWeight := int32(0)
	canaryNamespace := gatewayv1.Namespace(mocks.RolloutNamespace)
	sourceRuleName := gatewayv1.SectionName("main")
	requestTimeout := gatewayv1.Duration("55s")
	backendTimeout := gatewayv1.Duration("50s")
	retryAttempts := 3
	retryBackoff := gatewayv1.Duration("100ms")
	sessionName := "session"
	sessionType := gatewayv1.CookieBasedSessionPersistence
	pathType := gatewayv1.PathMatchPathPrefix
	pathValue := "/api"
	method := gatewayv1.HTTPMethodGet
	headerType := gatewayv1.HeaderMatchExact
	queryType := gatewayv1.QueryParamMatchExact

	sourceRule := gatewayv1.HTTPRouteRule{
		Name: &sourceRuleName,
		Matches: []gatewayv1.HTTPRouteMatch{
			{
				Path:        &gatewayv1.HTTPPathMatch{Type: &pathType, Value: &pathValue},
				Headers:     []gatewayv1.HTTPHeaderMatch{{Type: &headerType, Name: "Host", Value: "example.com"}},
				QueryParams: []gatewayv1.HTTPQueryParamMatch{{Type: &queryType, Name: "q", Value: "1"}},
				Method:      &method,
			},
		},
		Filters: []gatewayv1.HTTPRouteFilter{
			{
				Type:                  gatewayv1.HTTPRouteFilterRequestHeaderModifier,
				RequestHeaderModifier: &gatewayv1.HTTPHeaderFilter{Set: []gatewayv1.HTTPHeader{{Name: "X-Rule", Value: "main"}}},
			},
		},
		BackendRefs: []gatewayv1.HTTPBackendRef{
			{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.StableServiceName, Port: &port}, Weight: &stableWeight}},
			{
				// Canary at weight 0: the managed rule must clear it or it would serve nothing.
				BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.CanaryServiceName, Namespace: &canaryNamespace, Port: &port}, Weight: &canaryWeight},
				Filters: []gatewayv1.HTTPRouteFilter{
					{
						Type:                  gatewayv1.HTTPRouteFilterRequestHeaderModifier,
						RequestHeaderModifier: &gatewayv1.HTTPHeaderFilter{Set: []gatewayv1.HTTPHeader{{Name: "X-Backend", Value: "canary"}}},
					},
				},
			},
		},
		Timeouts:           &gatewayv1.HTTPRouteTimeouts{Request: &requestTimeout, BackendRequest: &backendTimeout},
		Retry:              &gatewayv1.HTTPRouteRetry{Codes: []gatewayv1.HTTPRouteRetryStatusCode{503}, Attempts: &retryAttempts, Backoff: &retryBackoff},
		SessionPersistence: &gatewayv1.SessionPersistence{SessionName: &sessionName, Type: &sessionType},
	}
	httpRoute := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Name: mocks.HTTPRouteName, Namespace: mocks.RolloutNamespace},
		Spec:       gatewayv1.HTTPRouteSpec{Rules: []gatewayv1.HTTPRouteRule{sourceRule}},
	}

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(httpRoute),
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		HTTPRoute: mocks.HTTPRouteName,
	})
	exactMatch := v1alpha1.StringMatch{Exact: "true"}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "X-Canary", HeaderValue: &exactMatch},
		},
	}

	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	require.Empty(t, err.Error())

	updatedHTTP, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().HTTPRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.HTTPRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	require.Len(t, updatedHTTP.Spec.Rules, 2)
	assert.Equal(t, sourceRule, updatedHTTP.Spec.Rules[0], "source rule must be left untouched")

	canaryHeaders, rpcErr := getHTTPHeaderRouteRuleList(&headerRouting)
	require.Empty(t, rpcErr.Error())
	managedName := gatewayv1.SectionName(mocks.ManagedRouteName)
	expected := *sourceRule.DeepCopy()
	expected.Name = &managedName
	expected.Matches[0].Headers = append(expected.Matches[0].Headers, canaryHeaders...)
	canaryRef := *sourceRule.BackendRefs[1].DeepCopy()
	canaryRef.Weight = nil
	expected.BackendRefs = []gatewayv1.HTTPBackendRef{canaryRef}
	assert.Equal(t, expected, updatedHTTP.Spec.Rules[1])
}

// TestSetGRPCHeaderRouteCopiesAllSourceRuleFields is the GRPCRoute counterpart of
// TestSetHTTPHeaderRouteCopiesAllSourceRuleFields.
func TestSetGRPCHeaderRouteCopiesAllSourceRuleFields(t *testing.T) {
	port := gatewayv1.PortNumber(80)
	stableWeight := int32(100)
	canaryWeight := int32(0)
	canaryNamespace := gatewayv1.Namespace(mocks.RolloutNamespace)
	sourceRuleName := gatewayv1.SectionName("main")
	sessionName := "session"
	sessionType := gatewayv1.HeaderBasedSessionPersistence
	methodMatchType := gatewayv1.GRPCMethodMatchExact
	service := "svc.Service"
	methodName := "Method"
	headerType := gatewayv1.GRPCHeaderMatchExact

	sourceRule := gatewayv1.GRPCRouteRule{
		Name: &sourceRuleName,
		Matches: []gatewayv1.GRPCRouteMatch{
			{
				Method:  &gatewayv1.GRPCMethodMatch{Type: &methodMatchType, Service: &service, Method: &methodName},
				Headers: []gatewayv1.GRPCHeaderMatch{{Type: &headerType, Name: "X-Tenant", Value: "a"}},
			},
		},
		Filters: []gatewayv1.GRPCRouteFilter{
			{
				Type:                  gatewayv1.GRPCRouteFilterRequestHeaderModifier,
				RequestHeaderModifier: &gatewayv1.HTTPHeaderFilter{Set: []gatewayv1.HTTPHeader{{Name: "X-Rule", Value: "main"}}},
			},
		},
		BackendRefs: []gatewayv1.GRPCBackendRef{
			{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.StableServiceName, Port: &port}, Weight: &stableWeight}},
			{
				BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: mocks.CanaryServiceName, Namespace: &canaryNamespace, Port: &port}, Weight: &canaryWeight},
				Filters: []gatewayv1.GRPCRouteFilter{
					{
						Type:                  gatewayv1.GRPCRouteFilterRequestHeaderModifier,
						RequestHeaderModifier: &gatewayv1.HTTPHeaderFilter{Set: []gatewayv1.HTTPHeader{{Name: "X-Backend", Value: "canary"}}},
					},
				},
			},
		},
		SessionPersistence: &gatewayv1.SessionPersistence{SessionName: &sessionName, Type: &sessionType},
	}
	grpcRoute := &gatewayv1.GRPCRoute{
		ObjectMeta: metav1.ObjectMeta{Name: mocks.GRPCRouteName, Namespace: mocks.RolloutNamespace},
		Spec:       gatewayv1.GRPCRouteSpec{Rules: []gatewayv1.GRPCRouteRule{sourceRule}},
	}

	rpcPluginImp := &RpcPlugin{
		LogCtx:              utils.SetupLog("text"),
		GatewayAPIClientset: gwFake.NewSimpleClientset(grpcRoute),
	}
	rollout := newRollout(mocks.StableServiceName, mocks.CanaryServiceName, &GatewayAPITrafficRouting{
		Namespace: mocks.RolloutNamespace,
		GRPCRoute: mocks.GRPCRouteName,
	})
	exactMatch := v1alpha1.StringMatch{Exact: "true"}
	headerRouting := v1alpha1.SetHeaderRoute{
		Name: mocks.ManagedRouteName,
		Match: []v1alpha1.HeaderRoutingMatch{
			{HeaderName: "X-Canary", HeaderValue: &exactMatch},
		},
	}

	err := rpcPluginImp.SetHeaderRoute(rollout, &headerRouting)
	require.Empty(t, err.Error())

	updatedGRPC, getErr := rpcPluginImp.GatewayAPIClientset.GatewayV1().GRPCRoutes(mocks.RolloutNamespace).Get(context.Background(), mocks.GRPCRouteName, metav1.GetOptions{})
	require.NoError(t, getErr)
	require.Len(t, updatedGRPC.Spec.Rules, 2)
	assert.Equal(t, sourceRule, updatedGRPC.Spec.Rules[0], "source rule must be left untouched")

	canaryHeaders, rpcErr := getGRPCHeaderRouteRuleList(&headerRouting)
	require.Empty(t, rpcErr.Error())
	managedName := gatewayv1.SectionName(mocks.ManagedRouteName)
	expected := *sourceRule.DeepCopy()
	expected.Name = &managedName
	expected.Matches[0].Headers = append(expected.Matches[0].Headers, canaryHeaders...)
	canaryRef := *sourceRule.BackendRefs[1].DeepCopy()
	canaryRef.Weight = nil
	expected.BackendRefs = []gatewayv1.GRPCBackendRef{canaryRef}
	assert.Equal(t, expected, updatedGRPC.Spec.Rules[1])
}
