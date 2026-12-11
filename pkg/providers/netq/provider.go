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

package netq

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"

	"github.com/mitchellh/mapstructure"
	"k8s.io/klog/v2"

	"github.com/dsx-ai-factory/topograph/internal/config"
	"github.com/dsx-ai-factory/topograph/internal/httpauth"
	"github.com/dsx-ai-factory/topograph/internal/httperr"
	"github.com/dsx-ai-factory/topograph/pkg/providers"
	"github.com/dsx-ai-factory/topograph/pkg/topology"
)

const NAME = "netq"

type Provider struct {
	params *ProviderParams
	creds  *Credentials
	client *http.Client
}

type ProviderParams struct {
	ApiURL string `mapstructure:"apiUrl"`

	// CACert is an optional PEM-encoded CA bundle trusted in addition to the
	// system roots when verifying the NetQ server certificate. Use it for NetQ
	// deployments with a self-signed or private-CA certificate.
	CACert string `mapstructure:"caCert"`
}

type Credentials struct {
	Username string `mapstructure:"username"`
	Password string `mapstructure:"password"`

	// InsecureSkipVerify turns off verification of the NetQ server certificate.
	// It is a convenience for validating against a NetQ instance in a trusted
	// environment, and is off by default. Prefer the caCert parameter.
	InsecureSkipVerify bool `mapstructure:"insecureSkipVerify"`
}

// ToMap returns a fresh credential map for shared authentication helpers.
func (c Credentials) ToMap() httpauth.Credentials {
	return httpauth.Credentials{
		"username": c.Username,
		"password": c.Password,
	}
}

func NamedLoader() (string, providers.Loader) {
	return NAME, Loader
}

func Loader(ctx context.Context, config providers.Config) (providers.Provider, *httperr.Error) {
	params, err := getParams(config.Params)
	if err != nil {
		return nil, httperr.NewError(http.StatusBadRequest, err.Error())
	}

	creds, err := getCreds(config.Creds)
	if err != nil {
		return nil, httperr.NewError(http.StatusBadRequest, err.Error())
	}

	client, err := newHTTPClient(params.CACert, creds.InsecureSkipVerify)
	if err != nil {
		return nil, httperr.NewError(http.StatusBadRequest, err.Error())
	}
	if creds.InsecureSkipVerify {
		klog.Warning("NetQ TLS certificate verification is disabled by insecureSkipVerify: the server is not authenticated")
	}

	return &Provider{
		params: params,
		creds:  creds,
		client: client,
	}, nil
}

// newHTTPClient returns a client that verifies the NetQ server certificate
// against the system roots plus the optional PEM-encoded caCert bundle, unless
// insecureSkipVerify is set. caCert is validated either way.
func newHTTPClient(caCert string, insecureSkipVerify bool) (*http.Client, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if insecureSkipVerify {
		tlsConfig.InsecureSkipVerify = insecureSkipVerify
	}
	if len(caCert) != 0 {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(caCert)) {
			return nil, fmt.Errorf("caCert does not contain a valid PEM-encoded certificate")
		}
		tlsConfig.RootCAs = pool
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	return &http.Client{Transport: transport}, nil
}

func getCreds(creds map[string]any) (*Credentials, error) {
	c := &Credentials{}
	if err := mapstructure.Decode(creds, c); err != nil {
		return nil, fmt.Errorf("failed to decode creds: %w", err)
	}

	for _, key := range []string{"username", "password"} {
		if v, ok := creds[key]; !ok || v == nil {
			return nil, fmt.Errorf("missing '%s'", key)
		}
	}

	return c, nil
}

func getParams(params map[string]any) (*ProviderParams, error) {
	p := &ProviderParams{}
	if err := config.Decode(params, p); err != nil {
		return nil, fmt.Errorf("failed to decode params: %w", err)
	}
	if len(p.ApiURL) == 0 {
		return nil, fmt.Errorf("apiUrl not provided")
	}

	return p, nil
}

func (p *Provider) GenerateTopologyConfig(ctx context.Context, _ *int, instances []topology.ComputeInstances) (*topology.Graph, *httperr.Error) {
	defer p.client.CloseIdleConnections()

	treeRoot, err := p.getNetworkTree(ctx, instances)
	if err != nil {
		return nil, err
	}

	graph := &topology.Graph{
		Tiers: treeRoot,
	}

	if domains, err := p.getNvlDomains(ctx); err != nil {
		klog.Warningf("Failed to get NVL domains: %v", err)
	} else {
		graph.Domains = domains
	}

	return graph, nil
}

// GetNodeInstances implements slurm.instanceMapper
func (p *Provider) GetNodeInstances(_ context.Context, nodes []string) ([]topology.ComputeInstances, error) {
	return providers.SelfNamedInstances(nodes, "local"), nil
}
