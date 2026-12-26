"""Generate a Grafana dashboard for the pgBackRest metrics exporter."""

import argparse
import json

PROMETHEUS = {"type": "prometheus", "uid": "${datasource}"}
CLUSTER = '{namespace="$namespace",cluster="$cluster"}'


def metric(name, **labels):
    return "pgbackrest_" + name + CLUSTER[:-1] + "".join(
        f',{key}="{value}"' for key, value in labels.items()
    ) + "}"


def latest_exporter(expression, source):
    timestamp = metric("collection_timestamp_seconds", source=source)
    current = "topk by (namespace, cluster) (1, " + timestamp + ")"
    return "(" + expression + " and on (namespace, cluster, instance) " + current + ")"


def query(expression, ref="A", *, instant=False, format=None, legend=None):
    target = {"refId": ref, "expr": expression, "instant": instant, "range": not instant}
    if format:
        target["format"] = format
    if legend:
        target["legendFormat"] = legend
    return target


def panel(id, title, kind, position, targets, *, options=None, fields=None, description=""):
    return {
        "id": id, "title": title, "type": kind, "description": description,
        "gridPos": dict(zip(("x", "y", "w", "h"), position)),
        "datasource": PROMETHEUS, "targets": targets,
        "fieldConfig": fields or {"defaults": {}, "overrides": []},
        "options": options or {},
    }


def stat(id, title, position, expression, unit, *, description="", thresholds=()):
    fields = {"unit": unit, "noValue": "—"}
    if thresholds:
        fields["thresholds"] = {"mode": "absolute", "steps": [
            {"color": color, "value": value} for value, color in thresholds
        ]}
    return panel(id, title, "stat", position, [query(expression, instant=True)],
                 fields={"defaults": fields, "overrides": []}, description=description,
                 options={"textMode": "value", "graphMode": "none", "colorMode": "value" if thresholds else "none",
                          "reduceOptions": {"calcs": ["lastNotNull"]}})


def graph(id, title, position, targets, unit, description):
    return panel(id, title, "timeseries", position, targets, description=description,
                 fields={"defaults": {
                     "unit": unit, "min": 0, "color": {"mode": "palette-classic"},
                     "custom": {"drawStyle": "line", "lineWidth": 2, "fillOpacity": 12},
                 }, "overrides": []},
                 options={"legend": {"showLegend": True, "displayMode": "table",
                                     "placement": "bottom", "calcs": ["lastNotNull", "max"]},
                          "tooltip": {"mode": "multi", "sort": "desc"}})


def field_override(name, **properties):
    return {"matcher": {"id": "byName", "options": name}, "properties": [
        {"id": key, "value": value} for key, value in properties.items()
    ]}


def runs_table():
    labels = [
        ("B", "Duration", "duration_seconds", None),
        ("C", "Logical data", "logical_bytes", None),
        ("D", "Uploaded", "uploaded_bytes", None),
        ("E", "Primary data", "source_bytes", "primary"),
        ("F", "Standby data", "source_bytes", "standby"),
    ]
    targets = [query("1000 * " + latest_exporter(metric("backup_run_requested_timestamp_seconds"), "cnpg"),
                     instant=True, format="table")]
    for ref, _, name, role in labels:
        source = metric("backup_run_" + name, source_role=role) if role else metric("backup_run_" + name)
        targets.append(query("max by (backup) (" + latest_exporter(source, "cnpg") + ")",
                             ref, instant=True, format="table"))
    fields = {
        "defaults": {"noValue": "—", "custom": {"align": "auto", "cellOptions": {"type": "auto"}}},
        "overrides": [
            field_override("Requested", unit="dateTimeAsLocal", **{"custom.width": 190}),
            field_override("Backup", **{"custom.width": 245}),
            field_override("Duration", unit="s", **{"custom.width": 85}),
            field_override("Type", **{"custom.width": 67}),
            field_override("Status", **{
                "custom.width": 100,
                "custom.cellOptions": {"type": "color-text"},
                "mappings": [{"type": "value", "options": {
                    "completed": {"text": "Completed", "color": "green"},
                    "failed": {"text": "Failed", "color": "red"},
                    "started": {"text": "Running", "color": "blue"},
                    "running": {"text": "Running", "color": "blue"},
                    "pending": {"text": "Pending", "color": "orange"},
                    "walArchivingFailing": {"text": "WAL error", "color": "red"},
                }}],
            }),
            *[field_override(name, unit="bytes", **{"custom.width": 113}) for _, name, _, _ in labels[1:]],
        ],
    }
    columns = {
        "backup": "Backup", "phase": "Status", "type": "Type", "Value #B": "Duration",
        "Value #E": "Primary data", "Value #F": "Standby data", "Value #D": "Uploaded",
        "Value #A": "Requested", "Value #C": "Logical data", "source_role": "Source", "pod": "Instance",
    }
    table = panel(10, "Backup runs", "table", (0, 4, 24, 10), targets, fields=fields,
                  options={"showHeader": True, "cellHeight": "sm",
                           "sortBy": [{"displayName": "Requested", "desc": True}]},
                  description="Latest 20 requests. Logical data counts newly backed-up file bytes. "
                              "Uploaded is the compressed size. The primary and standby split is available "
                              "for runs with source measurements.")
    table["transformations"] = [
        {"id": "joinByField", "options": {"byField": "backup", "mode": "outerTabular"}},
        {"id": "filterFieldsByName", "options": {"include": {"names": list(columns)}}},
        {"id": "organize", "options": {"indexByName": {name: index for index, name in enumerate(columns)},
                                      "renameByName": columns}},
    ]
    return table


def dashboard(uid, title, datasource, namespace, cluster):
    active = "sum(" + latest_exporter(
        'pgbackrest_backup_runs{namespace="$namespace",cluster="$cluster",phase=~"pending|started|running"}',
        "cnpg",
    ) + ")"
    resources = '{namespace="$namespace",pod=~"${cluster:regex}-[0-9]+",container=~"postgres|plugin-pgbackrest"}'
    read_source = []
    for role in ("primary", "standby"):
        series = "sum(" + latest_exporter(metric("backup_run_source_bytes", source_role=role), "cnpg") + ")"
        read_source.append(query(series, role[0].upper(), legend=role.title()))

    panels = [
        stat(1, "Active backups", (0, 0, 5, 4), active, "short"),
        stat(2, "Last full", (5, 0, 5, 4),
             "1000 * " + latest_exporter(metric("backup_last_success_timestamp_seconds", type="full"), "azure"),
             "dateTimeAsLocal"),
        stat(3, "WAL archive age", (10, 0, 5, 4),
             "time() - (" + latest_exporter(metric("latest_wal_blob_timestamp_seconds"), "azure") + " > 0)", "s",
             description="Age of the newest archived WAL segment in object storage. "
                         "PostgreSQL only generates new archive work when WAL advances.",
             thresholds=((None, "green"), (600, "orange"), (3600, "red"))),
        stat(4, "Repository size", (15, 0, 5, 4), "sum(" + latest_exporter(metric("repository_bytes"), "azure") + ")", "bytes"),
        stat(5, "WAL status", (20, 0, 4, 4), latest_exporter(metric("wal_archiver_healthy"), "cnpg"), "short",
             description="1 means CloudNativePG reports continuous archiving as healthy.",
             thresholds=((None, "red"), (1, "green"))),
        runs_table(),
        graph(11, "Recent backup bytes by source", (0, 14, 12, 7), read_source, "bytes",
              "Totals by role for the visible window of recent runs with source measurements. "
              "The run table shows the exact split per backup."),
        graph(12, "Upload rate", (12, 14, 12, 7), [
            query(latest_exporter("clamp_min(deriv(" + metric("repository_bytes", kind="backup") +
                                  "[5m]), 0)", "azure"), legend="Committed data"),
        ], "Bps", "Five-minute estimate from committed objects. In-flight multipart uploads are omitted."),
        graph(13, "CPU by pod and container", (0, 21, 12, 7), [
            query(f"sum by (pod, container) (rate(container_cpu_usage_seconds_total{resources}[2m]))",
                  legend="{{pod}} / {{container}}"),
        ], "cores", "Compare the database process and backup process on each instance."),
        graph(14, "Memory by pod and container", (12, 21, 12, 7), [
            query(f"sum by (pod, container) (container_memory_working_set_bytes{resources})",
                  legend="{{pod}} / {{container}}"),
        ], "bytes", "Working-set memory from cAdvisor."),
        graph(15, "Disk reads by pod and container", (0, 28, 12, 7), [
            query(f"sum by (pod, container) (rate(container_fs_reads_bytes_total{resources}[2m]))",
                  legend="{{pod}} / {{container}}"),
        ], "Bps", "Container filesystem I/O. Includes reads outside the logical backup copies."),
        graph(16, "Stored backups and WAL", (12, 28, 12, 7), [
            query(latest_exporter(metric("repository_bytes"), "azure"), legend="{{kind}}"),
        ], "bytes", "Committed objects in the repository, separated by base backups and WAL."),
    ]

    panels[4]["fieldConfig"]["defaults"]["mappings"] = [{"type": "value", "options": {
        "1": {"text": "Healthy", "color": "green"},
        "0": {"text": "Check WAL", "color": "red"},
    }}]

    def variable(name, label, expression, selected):
        return {"name": name, "label": label, "type": "query", "datasource": PROMETHEUS,
                "query": expression, "definition": expression, "refresh": 1,
                "current": {"value": selected, "text": selected, "selected": True}}

    return {
        "uid": uid, "title": title, "tags": ["pgbackrest", "postgresql", "backup"],
        "timezone": "browser", "schemaVersion": 39, "editable": True, "refresh": "30s",
        "time": {"from": "now-3h", "to": "now"}, "panels": panels,
        "templating": {"list": [
            {"name": "datasource", "label": "Prometheus", "type": "datasource", "query": "prometheus",
             "current": {"value": datasource, "text": datasource}},
            variable("namespace", "Namespace", "label_values(pgbackrest_backup_runs, namespace)", namespace),
            variable("cluster", "Cluster", 'label_values(pgbackrest_backup_runs{namespace="$namespace"}, cluster)', cluster),
        ]},
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--uid", default="pgbackrest-backups")
    parser.add_argument("--title", default="PostgreSQL Backups")
    parser.add_argument("--datasource", default="prometheus")
    parser.add_argument("--namespace", default="data-system")
    parser.add_argument("--cluster", required=True)
    args = parser.parse_args()
    print(json.dumps(dashboard(**vars(args)), indent=2))
