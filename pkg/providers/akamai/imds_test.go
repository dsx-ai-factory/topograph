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

package akamai

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

const imdsInstanceExample = `{
  "account_euuid": "fake-account",
  "backups": {"enabled": false},
  "host_uuid": "fake-host-uuid",
  "id": 12345,
  "image": {"id": "linode/ubuntu24.04", "label": "Ubuntu 24.04 LTS"},
  "label": "example-instance",
  "region": "us-iad",
  "specs": {"disk": 51200, "gpus": 0, "memory": 2048, "transfer": 2000, "vcpus": 1},
  "type": "g6-standard-1"
}`

func TestParseIMDSMetadata(t *testing.T) {
	for _, tt := range []struct{ name, body, wantErr string }{
		{"empty", "", "failed to parse"}, {"malformed", "not JSON", "failed to parse"},
		{"null", "null", "host_uuid"}, {"array", "[]", "failed to parse"},
		{"numeric ID only", `{"id":12345,"region":"us-iad"}`, "host_uuid"},
		{"blank host", `{"host_uuid":" ","region":"us-iad"}`, "host_uuid"},
		{"missing region", `{"host_uuid":"fake-host"}`, "region"},
		{"blank region", `{"host_uuid":"fake-host","region":" "}`, "region"},
		{"non-string host", `{"host_uuid":12345,"region":"us-iad"}`, "failed to parse"},
		{"non-string region", `{"host_uuid":"fake-host","region":12345}`, "failed to parse"},
		{"trailing JSON", `{"host_uuid":"fake-host","region":"us-iad"}{}`, "failed to parse"},
		{"full example", imdsInstanceExample, ""},
		{"trim whitespace", `{"host_uuid":" fake-host ","region":" us-iad "}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			metadata, err := parseIMDSMetadata(tt.body)
			if tt.wantErr != "" {
				require.Nil(t, metadata)
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.NotEmpty(t, metadata.HostUUID)
			require.NotEmpty(t, metadata.Region)
			require.Equal(t, strings.TrimSpace(metadata.HostUUID), metadata.HostUUID)
		})
	}
}

func TestPdshCmd(t *testing.T) {
	cmd := pdshCmd()
	assert.Contains(t, cmd, "-X PUT")
	assert.Contains(t, cmd, "'http://169.254.169.254/v1/token'")
	assert.Contains(t, cmd, "'http://169.254.169.254/v1/instance'")
	assert.Equal(t, `'it'\''s'`, shellQuote("it's"))
}

func TestParseIMDSOutput(t *testing.T) {
	out := bytes.NewBufferString(strings.Join([]string{
		`node1: {"host_uuid":"uuid1","region":"us-ord"}`,
		`node2: {"host_uuid":"uuid2","region":"us-sea"}`,
		`node3: {"host_uuid":"","region":"us-ord"}`,
		`node4: not-json`,
		`pdsh noise without separator`,
	}, "\n"))
	meta, err := parseIMDSOutput(out)
	require.NoError(t, err)
	require.Len(t, meta, 2)
	assert.Equal(t, "uuid1", meta["node1"].HostUUID)
	assert.Equal(t, "us-sea", meta["node2"].Region)
}

func TestGetNodeInstances(t *testing.T) {
	cis, err := getNodeInstances(map[string]*imdsMetadata{
		"node1": {HostUUID: "uuid1", Region: "us-ord"},
		"node2": {HostUUID: "uuid2", Region: "us-ord"},
		"node3": {HostUUID: "uuid3", Region: "us-sea"},
	})
	require.NoError(t, err)
	got := map[string]map[string]string{}
	for _, ci := range cis {
		got[ci.Region] = ci.Instances
	}
	assert.Equal(t, map[string]map[string]string{
		"us-ord": {"uuid1": "node1", "uuid2": "node2"},
		"us-sea": {"uuid3": "node3"},
	}, got)
}

func TestGetNodeInstancesFromIMDS(t *testing.T) {
	binDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "pdsh"), []byte("#!/bin/sh\nprintf '%s' \"$AKAMAI_TEST_PDSH_OUTPUT\"\n"), 0o700))
	t.Setenv("PATH", binDir)
	p := &Provider{}
	nodes := []string{"node1", "node2"}

	t.Run("no valid metadata", func(t *testing.T) {
		t.Setenv("AKAMAI_TEST_PDSH_OUTPUT", "node1: {}\nnode2: not-json\n")
		instances, err := p.GetNodeInstances(t.Context(), nodes)
		require.ErrorContains(t, err, "no valid Akamai IMDS metadata")
		require.Empty(t, instances)
	})

	t.Run("partial metadata", func(t *testing.T) {
		t.Setenv("AKAMAI_TEST_PDSH_OUTPUT", "node1: {\"host_uuid\":\"uuid1\",\"region\":\"us-ord\"}\nnode2: not-json\n")
		instances, err := p.GetNodeInstances(t.Context(), nodes)
		require.NoError(t, err)
		require.Equal(t, []topology.ComputeInstances{{Region: "us-ord", Instances: map[string]string{"uuid1": "node1"}}}, instances)
	})
}

func TestDuplicateIMDSHostUUID(t *testing.T) {
	for _, region := range []string{"us-ord", "us-sea"} {
		cis, err := getNodeInstances(map[string]*imdsMetadata{
			"node1": {HostUUID: "same-uuid", Region: "us-ord"},
			"node2": {HostUUID: "same-uuid", Region: region},
		})
		require.Nil(t, cis)
		require.ErrorContains(t, err, "duplicate Akamai host UUID")
	}
}
