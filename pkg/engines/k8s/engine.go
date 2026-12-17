// SPDX-FileCopyrightText: Copyright (c) 2024-2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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

package k8s

import (
	"context"
	"fmt"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/dsx-ai-factory/topograph/internal/config"
	"github.com/dsx-ai-factory/topograph/internal/httperr"
	internalk8s "github.com/dsx-ai-factory/topograph/internal/k8s"
	"github.com/dsx-ai-factory/topograph/pkg/engines"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

const NAME = "k8s"

type K8sEngine struct {
	config *rest.Config
	client kubernetes.Interface
	params *Params
	// cachedNodeMap contains resolved node names. A nil value marks a requested
	// Node that was not returned by the selector-filtered list and must be fetched.
	cachedNodeMap map[string]*corev1.Node
}

type Params struct {
	// NodeSelector (optional) specifies nodes participating in the topology
	NodeSelector map[string]string `mapstructure:"nodeSelector"`
	// FabricLabels optionally sets label keys by closest-first tier.
	FabricLabels []string `mapstructure:"fabricLabels"`
	// AcceleratorLabel optionally sets the accelerator label key.
	AcceleratorLabel string `mapstructure:"acceleratorLabel"`
	// AcceleratorDomainSourceLabel optionally selects an existing Kubernetes
	// Node label as the authoritative accelerator-domain source.
	AcceleratorDomainSourceLabel string `mapstructure:"acceleratorDomainSourceLabel"`

	// derived fields
	nodeListOpt *metav1.ListOptions
	labelKeys   *TopologyLabelKeys
}

func NamedLoader() (string, engines.Loader) {
	return NAME, Loader
}

func Loader(_ context.Context, params engines.Config) (engines.Engine, *httperr.Error) {
	p, err := getParameters(params)
	if err != nil {
		return nil, httperr.NewError(http.StatusBadRequest, err.Error())
	}

	config, err := rest.InClusterConfig()
	if err != nil {
		return nil, httperr.NewError(http.StatusBadGateway, err.Error())
	}

	if err := internalk8s.ConfigureClientRateLimits(config); err != nil {
		return nil, httperr.NewError(http.StatusBadRequest, err.Error())
	}

	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, httperr.NewError(http.StatusBadGateway, err.Error())
	}

	return &K8sEngine{
		config: config,
		client: client,
		params: p,
	}, nil
}

func getParameters(params engines.Config) (*Params, error) {
	p := &Params{}
	if err := config.Decode(params, p); err != nil {
		return nil, err
	}
	if p.AcceleratorLabel != "" && p.AcceleratorDomainSourceLabel != "" {
		return nil, fmt.Errorf("engine parameters acceleratorLabel and acceleratorDomainSourceLabel cannot be set together")
	}
	if p.AcceleratorDomainSourceLabel != "" {
		if err := internalk8s.ValidateLabelKey("acceleratorDomainSourceLabel", p.AcceleratorDomainSourceLabel); err != nil {
			return nil, err
		}
	}
	p.labelKeys = NewTopologyLabelKeys(p.FabricLabels, p.AcceleratorLabel)
	if err := p.labelKeys.Validate(); err != nil {
		return nil, err
	}

	if len(p.NodeSelector) != 0 {
		p.nodeListOpt = &metav1.ListOptions{
			LabelSelector: labels.Set(p.NodeSelector).String(),
		}
	}

	return p, nil
}

// RequiresDiscoveredNodesForRefresh keeps the previous labels when a refresh finds no nodes.
func (*K8sEngine) RequiresDiscoveredNodesForRefresh() bool {
	return true
}

// GenerateOutput reconciles managed topology labels for the resolved selection.
// A nil graph, or one with both Tiers and Domains nil, preserves existing labels.
// Otherwise, cached, selector-matching Nodes omitted from its output have their
// managed labels cleared; Nodes outside the selection and externally owned
// labels are preserved. Discovery errors must be handled before calling this
// method; the API server returns those errors before invoking output generation.
func (eng *K8sEngine) GenerateOutput(ctx context.Context, graph *topology.Graph, _ map[string]any) ([]byte, *httperr.Error) {
	if graph == nil || (graph.Tiers == nil && graph.Domains == nil) {
		return []byte("OK\n"), nil
	}
	nodeLabels, err := NewTopologyLabeler(eng.params.labelKeys).BuildNodeLabels(graph)
	if err != nil {
		return nil, httperr.NewError(http.StatusBadGateway, err.Error())
	}
	if err := eng.loadNodes(ctx); err != nil {
		return nil, httperr.NewError(http.StatusBadGateway, err.Error())
	}
	// A successful graph is authoritative for the resolved selection. Reconcile
	// excluded Nodes with no desired output labels, without adding fabric
	// vertices. Nil cache entries were not returned by the selector-filtered
	// list (or no longer exist), so they are not cleanup targets.
	for nodeName, node := range eng.cachedNodeMap {
		if node != nil {
			if _, present := nodeLabels[nodeName]; !present {
				nodeLabels[nodeName] = nil
			}
		}
	}
	for nodeName, labels := range nodeLabels {
		if err := eng.AddNodeLabels(ctx, nodeName, labels); err != nil {
			return nil, httperr.NewError(http.StatusBadGateway, err.Error())
		}
	}

	return []byte("OK\n"), nil
}
