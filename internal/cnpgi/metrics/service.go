/*
Copyright 2026, Opera Norway AS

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

package metrics

import (
	"context"

	"github.com/cloudnative-pg/cnpg-i/pkg/metrics"
)

// ServiceImplementation implements the CNPG-I Metrics gRPC service.
// It exposes pgBackRest backup, WAL, and stanza metrics following the same format
// as pgbackrest_exporter (https://github.com/woblerr/pgbackrest_exporter).
type ServiceImplementation struct {
	metrics.UnimplementedMetricsServer
	collector *Collector
}

// NewServiceImplementation creates a new ServiceImplementation backed by collector.
func NewServiceImplementation(collector *Collector) *ServiceImplementation {
	return &ServiceImplementation{
		collector: collector,
	}
}

// GetCapabilities returns the capabilities of the Metrics Service
func (s *ServiceImplementation) GetCapabilities(
	_ context.Context,
	_ *metrics.MetricsCapabilitiesRequest,
) (*metrics.MetricsCapabilitiesResult, error) {
	return &metrics.MetricsCapabilitiesResult{
		Capabilities: []*metrics.MetricsCapability{
			{
				Type: &metrics.MetricsCapability_Rpc{
					Rpc: &metrics.MetricsCapability_RPC{
						Type: metrics.MetricsCapability_RPC_TYPE_METRICS,
					},
				},
			},
		},
	}, nil
}

// Define returns the list of defined metrics
func (s *ServiceImplementation) Define(
	_ context.Context,
	_ *metrics.DefineMetricsRequest,
) (*metrics.DefineMetricsResult, error) {
	return &metrics.DefineMetricsResult{
		Metrics: metricDefinitions(),
	}, nil
}

// Collect performs a metric collection run and returns the current metric values
func (s *ServiceImplementation) Collect(
	ctx context.Context,
	req *metrics.CollectMetricsRequest,
) (*metrics.CollectMetricsResult, error) {
	collectResult, err := s.collector.Collect(ctx, req.GetClusterDefinition())
	if err != nil {
		return nil, err
	}

	return &metrics.CollectMetricsResult{
		Metrics: collectResult,
	}, nil
}
