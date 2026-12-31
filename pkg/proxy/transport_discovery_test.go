/*
Copyright 2026 The KubeSphere Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package proxy

import (
	"net/http"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRoundTripDisablesAggregatedDiscoveryForForwardedRequests(t *testing.T) {
	const aggregated = "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList,application/json"
	for _, path := range []string{"/api", "/apis"} {
		t.Run(path, func(t *testing.T) {
			var gotAccept string
			tr := &transport{restClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotAccept = r.Header.Get("Accept")
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})}}
			req, err := http.NewRequest(http.MethodGet, "https://upstream.example"+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept", aggregated)
			if _, err := tr.RoundTrip(req); err != nil {
				t.Fatal(err)
			}
			if gotAccept != "application/json" {
				t.Fatalf("forwarded Accept = %q, want application/json", gotAccept)
			}
			if req.Header.Get("Accept") != aggregated {
				t.Fatalf("original request was mutated: Accept = %q", req.Header.Get("Accept"))
			}
		})
	}
}

func TestRoundTripKeepsAcceptForNonDiscoveryRequests(t *testing.T) {
	var gotAccept string
	tr := &transport{restClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotAccept = r.Header.Get("Accept")
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}}
	req, err := http.NewRequest(http.MethodGet, "https://upstream.example/apis/cluster.x-k8s.io/v1beta2/clusters", nil)
	if err != nil {
		t.Fatal(err)
	}
	const accept = "application/json;as=Table;v=v1;g=meta.k8s.io,application/json"
	req.Header.Set("Accept", accept)
	if _, err := tr.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	if gotAccept != accept {
		t.Fatalf("forwarded Accept = %q, want %q", gotAccept, accept)
	}
}
