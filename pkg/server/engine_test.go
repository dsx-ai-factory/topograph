// SPDX-FileCopyrightText: Copyright (c) 2024 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/internal/k8s"
	"github.com/dsx-ai-factory/topograph/pkg/config"
	"github.com/dsx-ai-factory/topograph/pkg/engines"
	graphengine "github.com/dsx-ai-factory/topograph/pkg/engines/graph"
	k8sengine "github.com/dsx-ai-factory/topograph/pkg/engines/k8s"
	"github.com/dsx-ai-factory/topograph/pkg/providers"
	"github.com/dsx-ai-factory/topograph/pkg/providers/nodelabels"
	"github.com/dsx-ai-factory/topograph/pkg/registry"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

type resolvingEngine struct {
	received []topology.ComputeInstances
	calls    int
	output   func() ([]byte, *httperr.Error)
}

func (e *resolvingEngine) ResolveComputeInstances(_ context.Context, instances []topology.ComputeInstances, _ any) ([]topology.ComputeInstances, *httperr.Error) {
	e.calls++
	e.received = instances
	return instances, nil
}

func (e *resolvingEngine) GenerateOutput(_ context.Context, _ *topology.Graph, _ map[string]any) ([]byte, *httperr.Error) {
	if e.output != nil {
		return e.output()
	}
	return nil, nil
}

type discoveredNodesResolvingEngine struct {
	*resolvingEngine
}

func (*discoveredNodesResolvingEngine) RequiresDiscoveredNodesForRefresh() bool {
	return true
}

func TestKubernetesProviderFailurePreservesOutput(t *testing.T) {
	ctx := context.Background()
	client := fake.NewSimpleClientset(
		&corev1.Node{Name: "worker-a", Labels: map[string]string{"rack": "r1"}},
		&corev1.ConfigMap{Name: "topology", Namespace: "slurm"},
	)
	prv, err := nodelabels.New(client, map[string]any{"topologyLabels": []string{"rack"}})
	require.NoError(t, err)
	outputCalls := 0
	eng := &resolvingEngine{output: func() ([]byte, *httperr.Error) {
		outputCalls++
		cm, err := client.CoreV1().ConfigMaps("slurm").Get(ctx, "topology", metav1.GetOptions{})
		require.NoError(t, err)
		cm.Data = map[string]string{"topology.conf": "last successful topology"}
		_, err = client.CoreV1().ConfigMaps("slurm").Update(ctx, cm, metav1.UpdateOptions{})
		require.NoError(t, err)
		return []byte(cm.Data["topology.conf"]), nil
	}}
	oldSrv := srv
	oldProvider, oldEngine := registry.Providers["k8s-node-labels"], registry.Engines["test-output"]
	t.Cleanup(func() {
		srv = oldSrv
		registry.Providers["k8s-node-labels"] = oldProvider
		if oldEngine == nil {
			delete(registry.Engines, "test-output")
		} else {
			registry.Engines["test-output"] = oldEngine
		}
	})
	srv = &HttpServer{cfg: &config.Config{}}
	registry.Providers["k8s-node-labels"] = func(context.Context, providers.Config) (providers.Provider, *httperr.Error) { return prv, nil }
	registry.Engines["test-output"] = func(context.Context, engines.Config) (engines.Engine, *httperr.Error) { return eng, nil }
	request := &topology.Request{
		Provider: topology.Provider{Name: "k8s-node-labels"},
		Engine:   topology.Engine{Name: "test-output"},
		Nodes:    []topology.ComputeInstances{{Instances: map[string]string{"worker-a": "worker-a"}}},
	}
	_, herr := processTopologyRequest(request, false)
	require.Nil(t, herr)
	require.Equal(t, 1, outputCalls)
	before, err := client.CoreV1().ConfigMaps("slurm").Get(ctx, "topology", metav1.GetOptions{})
	require.NoError(t, err)
	client.ClearActions()
	require.NoError(t, client.CoreV1().Nodes().Delete(ctx, "worker-a", metav1.DeleteOptions{}))
	data, herr := processTopologyRequest(request, false)
	require.Nil(t, data)
	require.NotNil(t, herr)
	require.Equal(t, http.StatusServiceUnavailable, herr.Code())
	require.Equal(t, 1, outputCalls, "failed generation must not call the output engine")
	after, err := client.CoreV1().ConfigMaps("slurm").Get(ctx, "topology", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, before.Data, after.Data)
	for _, action := range client.Actions() {
		if action.GetResource().Resource == "configmaps" {
			require.Equal(t, "get", action.GetVerb(), "failed generation must not write the ConfigMap")
		}
	}
}

type resolvingProvider struct {
	instances []topology.ComputeInstances
	calls     int
}

func (p *resolvingProvider) GetComputeInstances(_ context.Context) ([]topology.ComputeInstances, *httperr.Error) {
	p.calls++
	return p.instances, nil
}

func (*resolvingProvider) GenerateTopologyConfig(_ context.Context, _ *int, _ []topology.ComputeInstances) (*topology.Graph, *httperr.Error) {
	return nil, nil
}

func TestProcessTopologyRequestUsesRequestCredentials(t *testing.T) {
	for _, name := range []string{"test", "http"} {
		t.Run(name, func(t *testing.T) {
			oldSrv := srv
			oldProvider, oldEngine := registry.Providers[name], registry.Engines["slurm"]
			t.Cleanup(func() {
				srv = oldSrv
				registry.Providers[name], registry.Engines["slurm"] = oldProvider, oldEngine
			})
			srv = &HttpServer{cfg: &config.Config{Credentials: map[string]any{"apiKey": "fake-config-key"}}}
			registry.Engines["slurm"] = func(context.Context, engines.Config) (engines.Engine, *httperr.Error) {
				return &resolvingEngine{}, nil
			}
			for _, creds := range []map[string]any{nil, {}, {"apiKey": "fake-request-key"}} {
				registry.Providers[name] = func(_ context.Context, cfg providers.Config) (providers.Provider, *httperr.Error) {
					require.Equal(t, creds, cfg.Creds)
					return &resolvingProvider{}, nil
				}
				_, err := processTopologyRequest(&topology.Request{
					Provider: topology.Provider{Name: name, Creds: creds},
					Engine:   topology.Engine{Name: "slurm"},
				}, false)
				require.Nil(t, err)
			}
		})
	}
}

func TestResolveComputeInstancesPrecedence(t *testing.T) {
	requested := []topology.ComputeInstances{{
		Region:    "request",
		Instances: map[string]string{"request-instance": "request-node"},
	}}
	provided := []topology.ComputeInstances{{
		Region:    "provider",
		Instances: map[string]string{"provider-instance": "provider-node"},
	}}

	t.Run("request instances win and still pass through engine", func(t *testing.T) {
		eng := &resolvingEngine{}
		prv := &resolvingProvider{instances: provided}

		actual, httpErr := resolveComputeInstances(context.Background(), eng, prv, requested)

		require.Nil(t, httpErr)
		require.Equal(t, requested, actual)
		require.Equal(t, requested, eng.received)
		require.Equal(t, 1, eng.calls)
		require.Zero(t, prv.calls)
	})

	t.Run("provider instances pass through engine", func(t *testing.T) {
		eng := &resolvingEngine{}
		prv := &resolvingProvider{instances: provided}

		actual, httpErr := resolveComputeInstances(context.Background(), eng, prv, nil)

		require.Nil(t, httpErr)
		require.Equal(t, provided, actual)
		require.Equal(t, provided, eng.received)
		require.Equal(t, 1, eng.calls)
		require.Equal(t, 1, prv.calls)
	})

	t.Run("an empty provider result remains authoritative", func(t *testing.T) {
		eng := &resolvingEngine{}
		prv := &resolvingProvider{instances: []topology.ComputeInstances{}}

		actual, httpErr := resolveComputeInstances(context.Background(), eng, prv, nil)

		require.Nil(t, httpErr)
		require.Empty(t, actual)
		require.Zero(t, eng.calls)
		require.Equal(t, 1, prv.calls)
	})
}

type retrier struct {
	codes    []int
	attempts int
}

func (r *retrier) callback(_ *topology.Request) ([]byte, *httperr.Error) {
	r.attempts++
	var code int
	if len(r.codes) == 0 {
		code = http.StatusInternalServerError
	} else {
		code = r.codes[0]
		r.codes = r.codes[1:]
	}

	if code == http.StatusOK {
		return []byte{1, 2, 3, 4, 5}, nil
	}

	return nil, httperr.NewError(code, "error")
}

type discoveringProvider struct {
	providers.Provider
	client kubernetes.Interface
}

func (p *discoveringProvider) GetComputeInstances(ctx context.Context) ([]topology.ComputeInstances, *httperr.Error) {
	nodes, err := p.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, httperr.NewError(http.StatusBadGateway, err.Error())
	}
	return k8s.GetComputeInstances(nodes), nil
}

func TestConfiguredRefreshMetrics(t *testing.T) {
	const (
		statusName  = "topograph_topology_last_refresh_status_code"
		successName = "topograph_topology_last_success_timestamp_seconds"
	)
	value := func(name string) float64 {
		t.Helper()
		families, err := prometheus.DefaultGatherer.Gather()
		require.NoError(t, err)
		for _, family := range families {
			if family.GetName() == name {
				require.Len(t, family.GetMetric(), 1)
				return family.GetMetric()[0].GetGauge().GetValue()
			}
		}
		t.Fatalf("metric %s is missing", name)
		return 0
	}

	oldSrv, oldBackOff := srv, backOff
	t.Cleanup(func() { srv, backOff = oldSrv, oldBackOff })
	topologyPath := filepath.Join(t.TempDir(), "topology.json")
	srv = &HttpServer{cfg: &config.Config{
		Provider: topology.Provider{Name: "test-refresh"},
		Engine:   topology.Engine{Name: graphengine.NAME, Params: map[string]any{"topologyConfigPath": topologyPath}},
	}}
	backOff = time.Millisecond

	ctx := context.Background()
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
		Name:   "worker-a",
		Labels: map[string]string{"rack": "r1"},
		Annotations: map[string]string{
			topology.KeyNodeInstance: "worker-a",
			topology.KeyNodeRegion:   "test-region",
		},
	}}
	client := fake.NewSimpleClientset(node)
	prv, err := nodelabels.New(client, map[string]any{"topologyLabels": []string{"rack"}})
	require.NoError(t, err)
	oldEngine := registry.Engines[graphengine.NAME]
	registry.Engines[graphengine.NAME] = graphengine.Loader
	registry.Providers["test-refresh"] = func(context.Context, providers.Config) (providers.Provider, *httperr.Error) {
		return &discoveringProvider{Provider: prv, client: client}, nil
	}
	t.Cleanup(func() {
		delete(registry.Providers, "test-refresh")
		registry.Engines[graphengine.NAME] = oldEngine
	})

	parseRequest := func(body string) *generationRequest {
		t.Helper()
		response := httptest.NewRecorder()
		request := readRequest(response, httptest.NewRequest(http.MethodPost, "/v1/generate", strings.NewReader(body)))
		require.NotNil(t, request, response.Body.String())
		return request
	}
	_, herr := processRequest(parseRequest("{}"))
	require.Nil(t, herr)
	require.EqualValues(t, http.StatusOK, value(statusName))
	success := value(successName)
	require.Positive(t, success)
	before, err := os.ReadFile(topologyPath)
	require.NoError(t, err)
	require.Contains(t, string(before), "worker-a")

	require.NoError(t, client.CoreV1().Nodes().Delete(ctx, "worker-a", metav1.DeleteOptions{}))
	_, herr = processRequest(parseRequest("{}"))
	require.NotNil(t, herr)
	require.Equal(t, http.StatusServiceUnavailable, herr.Code())
	require.EqualValues(t, http.StatusServiceUnavailable, value(statusName))
	require.Equal(t, success, value(successName))
	after, err := os.ReadFile(topologyPath)
	require.NoError(t, err)
	require.Equal(t, before, after)

	var kubernetesEngine engines.Engine = &k8sengine.K8sEngine{}
	refreshEngine, ok := kubernetesEngine.(discoveredNodesRefreshEngine)
	require.True(t, ok, "the Kubernetes engine must opt in to the empty refresh guard")
	require.True(t, refreshEngine.RequiresDiscoveredNodesForRefresh())

	// A Kubernetes refresh also fails before the engine can reconcile labels.
	oldK8sEngine := registry.Engines[k8sengine.NAME]
	t.Cleanup(func() { registry.Engines[k8sengine.NAME] = oldK8sEngine })
	outputCalls := 0
	registry.Engines[k8sengine.NAME] = func(context.Context, engines.Config) (engines.Engine, *httperr.Error) {
		return &discoveredNodesResolvingEngine{
			resolvingEngine: &resolvingEngine{output: func() ([]byte, *httperr.Error) {
				outputCalls++
				return nil, nil
			}},
		}, nil
	}
	srv.cfg.Engine.Name = k8sengine.NAME
	_, herr = processRequest(parseRequest("{}"))
	require.NotNil(t, herr)
	require.Equal(t, http.StatusServiceUnavailable, herr.Code())
	require.Zero(t, outputCalls)
	srv.cfg.Engine.Name = graphengine.NAME

	// Explicit engine and provider selection still permits an empty graph.
	_, herr = processRequest(parseRequest(`{"provider":{"name":"test-refresh"},"engine":{"name":"graph"}}`))
	require.Nil(t, herr)
	require.EqualValues(t, http.StatusServiceUnavailable, value(statusName))
	require.Equal(t, success, value(successName))

	_, err = client.CoreV1().Nodes().Create(ctx, node.DeepCopy(), metav1.CreateOptions{})
	require.NoError(t, err)
	_, herr = processRequest(parseRequest(`{"nodes":[{"instances":{"worker-a":"worker-a"}}]}`))
	require.Nil(t, herr)
	require.EqualValues(t, http.StatusServiceUnavailable, value(statusName))
	require.Equal(t, success, value(successName))

	// Use a retryable error different from the last completed 503 so
	// recording an intermediate outcome would change the observed status.
	attempts := 0
	eng := &resolvingEngine{output: func() ([]byte, *httperr.Error) {
		attempts++
		if attempts == 1 {
			return nil, httperr.NewError(http.StatusInternalServerError, "temporary output failure")
		}
		require.EqualValues(t, http.StatusServiceUnavailable, value(statusName))
		require.Equal(t, success, value(successName))
		return nil, nil
	}}
	registry.Engines[graphengine.NAME] = func(context.Context, engines.Config) (engines.Engine, *httperr.Error) {
		return eng, nil
	}

	_, herr = processRequest(parseRequest("{}"))
	require.Nil(t, herr)
	require.Equal(t, 2, attempts)
	require.EqualValues(t, http.StatusOK, value(statusName))
	require.Greater(t, value(successName), success)
}

func TestHasDiscoveredNodes(t *testing.T) {
	require.True(t, hasDiscoveredNodes(&topology.Graph{
		Domains: topology.DomainMap{"accelerator": {"node-1": {InstanceID: "node-1"}}},
	}))
	require.False(t, hasDiscoveredNodes(nil))
	require.False(t, hasDiscoveredNodes(&topology.Graph{
		Tiers:     &topology.Vertex{Vertices: map[string]*topology.Vertex{}},
		Domains:   topology.DomainMap{},
		Instances: map[string]topology.Instance{},
	}))
}

func TestProcessRequestWithRetries(t *testing.T) {
	backOff = time.Millisecond
	defer func() { backOff = defaultBackOff }()

	tr := &topology.Request{
		Provider: topology.Provider{
			Name: "test",
		},
		Engine: topology.Engine{
			Name: "test",
		},
	}

	testCases := []struct {
		name     string
		retrier  *retrier
		err      string
		code     int
		attempts int
	}{
		{
			name:     "Case 1: retry and failure",
			retrier:  &retrier{},
			err:      "error",
			code:     500,
			attempts: maxRetries,
		},
		{
			name:     "Case 2: retry and success",
			retrier:  &retrier{codes: []int{http.StatusInternalServerError, http.StatusOK}},
			attempts: 2,
		},
		{
			name:     "Case 3: user error",
			retrier:  &retrier{codes: []int{http.StatusBadRequest}},
			err:      "error",
			code:     400,
			attempts: 1,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ret, err := processRequestWithRetries(tr, tc.retrier.callback)
			if len(tc.err) != 0 {
				require.EqualError(t, err, tc.err)
				require.Equal(t, tc.code, err.Code())
			} else {
				require.Nil(t, err)
				require.Equal(t, []byte{1, 2, 3, 4, 5}, ret)
			}
			require.Equal(t, tc.attempts, tc.retrier.attempts)
		})
	}
}

func TestProcessTopologyRequest(t *testing.T) {
	srv = &HttpServer{
		cfg: &config.Config{},
	}
	testCases := []struct {
		name string
		tr   *topology.Request
		cfg  string
		err  string
		code int
	}{
		{
			name: "Case 1: invalid engine name",
			tr: &topology.Request{
				Engine: topology.Engine{Name: "bad"},
			},
			err:  `unsupported engine "bad"`,
			code: http.StatusBadRequest,
		},
		{
			name: "Case 2: invalid provider name",
			tr: &topology.Request{
				Engine:   topology.Engine{Name: "slurm"},
				Provider: topology.Provider{Name: "bad"},
			},
			err:  `unsupported provider "bad"`,
			code: http.StatusBadRequest,
		},
		{
			name: "Case 3: invalid engine parameters",
			tr: &topology.Request{
				Engine: topology.Engine{
					Name: "slinky",
					Params: map[string]any{
						"namespace":             "data",
						"topologyConfigPath":    "data",
						"topologyConfigmapName": "data",
					},
				},
				Provider: topology.Provider{Name: "test"},
			},
			err:  `must specify engine parameter "podSelector"`,
			code: http.StatusBadRequest,
		},
		{
			name: "Case 4: invalid provider parameters",
			tr: &topology.Request{
				Engine: topology.Engine{Name: "slurm"},
				Provider: topology.Provider{
					Name:   "test",
					Params: map[string]any{"modelFileName": "not_exist.yaml"},
				},
			},
			err:  `failed to read model file not_exist.yaml: failed to read not_exist.yaml: open models/not_exist.yaml: file does not exist`,
			code: http.StatusBadRequest,
		},
		{
			name: "Case 5: valid input",
			tr: &topology.Request{
				Engine: topology.Engine{Name: "slurm"},
				Provider: topology.Provider{
					Name:   "test",
					Params: map[string]any{"modelFileName": "small-tree.yaml"},
				},
			},
			cfg: `SwitchName=S1 Switches=S[2-3]
SwitchName=S2 Nodes=I[21-22,25]
SwitchName=S3 Nodes=I[34-36]
`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := processTopologyRequest(tc.tr, false)
			if len(tc.err) != 0 {
				require.NotNil(t, err)
				require.EqualError(t, err, tc.err)
				require.Equal(t, tc.code, err.Code())
			} else {
				require.Nil(t, err)
				require.Equal(t, tc.cfg, string(data))
			}
		})
	}
}
