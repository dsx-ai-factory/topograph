// SPDX-FileCopyrightText: Copyright (c) 2025-2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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
	"bytes"
	"context"
	"fmt"
	"hash/fnv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/klog/v2"

	internalconfig "github.com/dsx-ai-factory/topograph/internal/config"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

// HashLabelValue returns a stable substitute for val that is always a valid
// Kubernetes label value: "x" followed by the hex FNV-64a hash of val.
func HashLabelValue(val string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(val))
	return fmt.Sprintf("x%x", h.Sum64())
}

type nodeSelectorConfig struct {
	NodeSelector map[string]string `mapstructure:"nodeSelector"`
}

// NodeListOptions decodes a provider's optional nodeSelector into Kubernetes
// list options. Other provider parameters are intentionally ignored.
func NodeListOptions(params map[string]any) (*metav1.ListOptions, error) {
	config := nodeSelectorConfig{}
	if err := internalconfig.Decode(params, &config); err != nil {
		return nil, err
	}
	if len(config.NodeSelector) == 0 {
		return nil, nil
	}

	return &metav1.ListOptions{LabelSelector: labels.Set(config.NodeSelector).String()}, nil
}

// GetNodes lists Nodes and resolves request-specific identity sources into their
// in-memory canonical annotations. The Kubernetes objects remain unchanged.
func GetNodes(ctx context.Context, client kubernetes.Interface, opt *metav1.ListOptions) (*corev1.NodeList, error) {
	if opt == nil {
		opt = &metav1.ListOptions{}
	}

	nodes, err := client.CoreV1().Nodes().List(ctx, *opt)
	if err != nil {
		return nil, fmt.Errorf("failed to list node in the cluster: %v", err)
	}

	return resolveNodeMetadata(ctx, nodes), nil
}

func GetPodsByLabels(ctx context.Context, client kubernetes.Interface, namespace string, l map[string]string) (*corev1.PodList, error) {
	opt := metav1.ListOptions{LabelSelector: labels.SelectorFromSet(l).String()}
	return client.CoreV1().Pods(namespace).List(ctx, opt)
}

func IsPodReady(pod *corev1.Pod) bool {
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// ValidateLabelKey validates a required Kubernetes label key and identifies
// its configuration location in any returned error.
func ValidateLabelKey(location, key string) error {
	if errs := validation.IsQualifiedName(key); len(errs) != 0 {
		return fmt.Errorf("%s %q is not a valid Kubernetes label key: %s",
			location, key, strings.Join(errs, "; "))
	}
	return nil
}

func GetDaemonSetPods(ctx context.Context, client kubernetes.Interface, name, namespace, nodename string) (*corev1.PodList, error) {
	ds, err := client.AppsV1().DaemonSets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	opt := metav1.ListOptions{
		LabelSelector: labels.Set(ds.Spec.Selector.MatchLabels).String(),
	}
	if len(nodename) != 0 {
		opt.FieldSelector = "spec.nodeName=" + nodename
	}

	return client.CoreV1().Pods(namespace).List(ctx, opt)
}

func ExecInPod(ctx context.Context, client kubernetes.Interface, config *rest.Config, name, namespace string, cmd []string) (*bytes.Buffer, error) {
	return ExecInPodContainer(ctx, client, config, name, namespace, "", cmd)
}

// ExecInPodContainer is ExecInPod for a named container; an empty container
// selects the pod's default. On a streaming error, the returned buffer retains
// any stdout already received, since CLI diagnostics may be written there.
func ExecInPodContainer(ctx context.Context, client kubernetes.Interface, config *rest.Config, name, namespace, container string, cmd []string) (*bytes.Buffer, error) {
	execOpts := &corev1.PodExecOptions{
		Container: container,
		Command:   cmd,
		Stdin:     false,
		Stdout:    true,
		Stderr:    true,
		TTY:       false,
	}

	req := client.CoreV1().RESTClient().Post().
		Resource("pods").
		Namespace(namespace).
		Name(name).
		SubResource("exec").
		VersionedParams(execOpts, scheme.ParameterCodec)

	executor, err := remotecommand.NewSPDYExecutor(config, "POST", req.URL())
	if err != nil {
		return nil, fmt.Errorf("failed to execute command %v in pod %s/%s: %v", cmd, namespace, name, err)
	}

	var stdout, stderr bytes.Buffer
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdout: &stdout,
		Stderr: &stderr,
	})

	if err != nil {
		strerr := strings.ReplaceAll(stderr.String(), "\n", " ")
		return &stdout, fmt.Errorf("failed to execute command %v in pod %s/%s: %s: %w", cmd, namespace, name, strerr, err)
	}

	return &stdout, nil
}

// GetComputeInstances builds a ComputeInstances list from the identity
// annotations returned by GetNodes (broker defaults or configured metadata
// sources). Nodes missing either annotation are skipped with a warning.
func GetComputeInstances(nodes *corev1.NodeList) []topology.ComputeInstances {
	regions := make(map[string]map[string]string)
	regionNames := []string{}
	for _, node := range nodes.Items {
		instance, ok := node.Annotations[topology.KeyNodeInstance]
		if !ok {
			klog.Warningf("missing %q annotation in node %s", topology.KeyNodeInstance, node.Name)
			continue
		}
		region, ok := node.Annotations[topology.KeyNodeRegion]
		if !ok {
			klog.Warningf("missing %q annotation in node %s", topology.KeyNodeRegion, node.Name)
			continue
		}
		if _, ok = regions[region]; !ok {
			regions[region] = make(map[string]string)
			regionNames = append(regionNames, region)
		}
		regions[region][instance] = node.Name
	}

	cis := make([]topology.ComputeInstances, 0, len(regions))
	for _, region := range regionNames {
		cis = append(cis, topology.ComputeInstances{Region: region, Instances: regions[region]})
	}

	return cis
}
