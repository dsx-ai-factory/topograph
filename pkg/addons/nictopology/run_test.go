// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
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

package nictopology

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"
)

const emptyLLDPJSON = `{"lldp":[{"interface":[]}]}`

// newLoop returns a Loop whose collector reads two PCI-backed NICs and the
// given LLDP runner, publishing to a fake dynamic client.
func newLoop(t *testing.T, lldp Runner) (*Loop, func() error) {
	t.Helper()
	root := t.TempDir()
	for iface, pci := range map[string]string{"roce_vf_r0": "0000:3b:00.0", "roce_vf_r1": "0000:5e:00.0"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, "class", "net", iface), 0o755))
		require.NoError(t, os.Symlink(filepath.Join("..", "..", pci), filepath.Join(root, "class", "net", iface, "device")))
	}
	dyn := newDynamic()
	l := &Loop{
		Collector: &Collector{
			LLDP:  lldp,
			GPU:   staticTopology{inv: mustInventory(t, inventory), m: mustMatrix(t, ddMatrix)},
			Sysfs: Sysfs{Root: root},
		},
		Publisher: &Publisher{Client: dyn, Namespace: ns, Release: release, Node: node("n1", "uid-1")},
		Interval:  time.Hour,
	}
	exists := func() error {
		_, err := dyn.Resource(GVR).Namespace(ns).Get(context.Background(), "node-uid-1", metav1.GetOptions{})
		return err
	}
	return l, exists
}

func TestLoopOnce(t *testing.T) {
	ctx := context.Background()
	good := fakeRunner{"lldpcli -f": lldpJSON}
	l, exists := newLoop(t, good)

	require.NoError(t, l.Once(ctx))
	require.NoError(t, exists(), "a successful refresh publishes the record")

	// A failed collection returns the error and keeps the previous record.
	l.Collector.LLDP = fakeRunner{}
	require.Error(t, l.Once(ctx))
	require.NoError(t, exists())

	// An empty result keeps the record until it persists for
	// emptyRefreshesBeforeDelete consecutive refreshes.
	l.Collector.LLDP = fakeRunner{"lldpcli -f": emptyLLDPJSON}
	for i := 1; i < emptyRefreshesBeforeDelete; i++ {
		require.NoError(t, l.Once(ctx))
		require.NoError(t, exists(), "refresh %d with no neighbors must keep the record", i)
	}
	// A refresh with neighbors resets the count.
	l.Collector.LLDP = good
	require.NoError(t, l.Once(ctx))
	l.Collector.LLDP = fakeRunner{"lldpcli -f": emptyLLDPJSON}
	for i := 1; i < emptyRefreshesBeforeDelete; i++ {
		require.NoError(t, l.Once(ctx))
		require.NoError(t, exists())
	}
	require.NoError(t, l.Once(ctx))
	require.True(t, apierrors.IsNotFound(exists()), "the record is deleted after %d empty refreshes", emptyRefreshesBeforeDelete)
}

func TestLoopOncePublishError(t *testing.T) {
	ctx := context.Background()
	l, exists := newLoop(t, fakeRunner{"lldpcli -f": lldpJSON})
	// A record owned by another release is never adopted.
	foreign := *l.Publisher
	foreign.Release = "other"
	require.NoError(t, foreign.Publish(ctx, status("GPU-a")))

	require.ErrorContains(t, l.Once(ctx), "refusing to adopt")
	require.NoError(t, exists(), "the foreign record is left alone")
}

func TestLoopRunStopsOnCancel(t *testing.T) {
	l, exists := newLoop(t, fakeRunner{"lldpcli -f": lldpJSON})
	l.Interval = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	require.Eventually(t, func() bool { return exists() == nil }, 5*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the context was cancelled")
	}
}

func TestRunCleanupStopsOnCancel(t *testing.T) {
	c := &Cleaner{Dynamic: newDynamic(), Kube: kubefake.NewSimpleClientset(), Namespace: ns, Release: release}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { RunCleanup(ctx, c, true, 10*time.Millisecond); close(done) }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunCleanup did not return after the context was cancelled")
	}
}
