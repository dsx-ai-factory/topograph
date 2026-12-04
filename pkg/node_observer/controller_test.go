// SPDX-FileCopyrightText: Copyright (c) 2025 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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

package node_observer

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

func TestNewController(t *testing.T) {
	ctx := context.TODO()

	cfg := &Config{
		Provider: topology.Provider{Name: "test"},
	}

	testCases := []struct {
		name      string
		trigger   Trigger
		apiServer APIServer
		err       string
	}{
		{
			name: "Case 1: bad trigger",
			trigger: Trigger{
				PodSelector: &metav1.LabelSelector{
					MatchExpressions: []metav1.LabelSelectorRequirement{
						{Operator: "BAD"},
					},
				},
			},
			err: `"BAD" is not a valid label selector operator`,
		},
		{
			name: "Case 2: bad API server selector",
			apiServer: APIServer{
				PodSelector: &metav1.LabelSelector{
					MatchExpressions: []metav1.LabelSelectorRequirement{
						{Operator: "BAD"},
					},
				},
			},
			err: `"BAD" is not a valid label selector operator`,
		},
		{
			name: "Case 3: valid input",
			trigger: Trigger{
				PodSelector: &metav1.LabelSelector{
					MatchLabels: map[string]string{"key": "val"},
					MatchExpressions: []metav1.LabelSelectorRequirement{
						{Key: "key", Operator: "In", Values: []string{"val"}},
					},
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg.Trigger = tc.trigger
			cfg.APIServer = tc.apiServer
			_, err := NewController(ctx, nil, cfg)
			if len(tc.err) != 0 {
				require.EqualError(t, err, tc.err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestControllerRequestsServerConfiguration(t *testing.T) {
	cfg := &Config{
		GenerateTopologyURL: "http://topograph.invalid/v1/generate",
		Provider: topology.Provider{
			Name:   "k8s-node-labels",
			Creds:  map[string]any{"apiKey": "fake-observer-key"},
			Params: map[string]any{"topologyLabels": []string{"example.com/rack"}, "requireReady": true},
		},
	}
	controller, err := NewController(context.Background(), fake.NewSimpleClientset(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { controller.Stop(nil) })

	// Provider settings still control watches, but are never sent to the API.
	require.Equal(t, []string{"example.com/rack"}, controller.reconciler.nodeLabels)
	require.True(t, controller.reconciler.nodeReadiness)
	for range 2 {
		req, httpErr := controller.reconciler.reqFunc()
		require.Nil(t, httpErr)
		require.Equal(t, http.MethodPost, req.Method)
		require.Equal(t, cfg.GenerateTopologyURL, req.URL.String())
		require.Equal(t, "application/json", req.Header.Get("Content-Type"))
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.NoError(t, req.Body.Close())
		require.Equal(t, "{}", string(body))
	}
}
