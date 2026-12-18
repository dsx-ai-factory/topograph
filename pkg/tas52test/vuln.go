// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package tas52test exists only to validate the code scanning ruleset rule
// (TAS-52). It intentionally contains insecure code. Do not merge.
package tas52test

import (
	"crypto/tls"
	"net/http"
	"os"
	"os/exec"
)

// Run executes a command named by the query string.
func Run(w http.ResponseWriter, r *http.Request) {
	out, _ := exec.Command(r.URL.Query().Get("cmd")).CombinedOutput()
	_, _ = w.Write(out)
}

// Read returns a file named by the query string.
func Read(w http.ResponseWriter, r *http.Request) {
	data, _ := os.ReadFile(r.URL.Query().Get("file"))
	_, _ = w.Write(data)
}

// Client skips TLS certificate verification.
func Client() *http.Client {
	return &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
}
