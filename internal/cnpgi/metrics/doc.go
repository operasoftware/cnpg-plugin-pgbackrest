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

// Package metrics implements the CNPG-I Metrics service for the pgBackRest plugin.
//
// Metric names, label sets, HELP descriptions, and semantics follow
// pgbackrest_exporter v0.25.0 (https://github.com/woblerr/pgbackrest_exporter,
// Copyright (c) 2021 - 2026 woblerr, MIT License; see NOTICE) so existing
// Prometheus consumers and dashboards (such as Grafana Dashboard 17709) work
// without modification or HELP metadata conflicts.
//
// Although pgbackrest_exporter exports its backrest package, importing it directly
// is unsuitable for the CNPG-I sidecar: it registers gauges into the process-global
// Prometheus DefaultRegisterer without synchronization, invokes pgbackrest via
// exec.Command without context cancellation/timeouts or per-invocation environment
// variables (which this plugin needs for Kubernetes Secret credentials and CLI
// repository options), and pulls exporter-toolkit HTTP/systemd dependencies into
// the sidecar image.
//
// Instead, Runnable periodically collects pgBackRest catalog and lock status in the
// background on the cluster's current primary pod (configured via Archive.spec.metrics),
// short-circuiting on standby pods and waking immediately on failover so scrapes on
// the PostgreSQL /metrics endpoint are always served from memory without blocking on
// object storage.
package metrics
