"""Render namespaced Kubernetes resources for the optional pgBackRest exporter."""

import argparse
import hashlib
import json
from pathlib import Path

from dashboard import dashboard


def resources(args):
    name = args.name
    labels = {"app.kubernetes.io/name": name}
    metadata = {"name": name, "namespace": args.namespace, "labels": labels}
    metrics_labels = {**labels, "pgbackrest.io/metrics-service": "true"}
    exporter = Path(__file__).with_name("exporter.py").read_text()
    checksum = hashlib.sha256(exporter.encode()).hexdigest()

    def resource(api, kind, **details):
        return {"apiVersion": api, "kind": kind, "metadata": metadata, **details}

    env = {"CNPG_NAMESPACE": args.namespace, "CNPG_CLUSTER": args.cluster}
    mounts = [{"name": "program", "mountPath": "/app", "readOnly": True}]
    volumes = [{"name": "program", "configMap": {"name": name}}]
    if args.azure_secret:
        env.update({
            "AZURE_STORAGE_ACCOUNT": args.azure_account, "AZURE_CONTAINER": args.azure_container,
            "AZURE_PREFIX": args.azure_prefix, "PGBACKREST_STANZA": args.stanza or args.cluster,
        })
        mounts.append({"name": "azure-auth", "mountPath": "/var/run/backup-auth", "readOnly": True})
        volumes.append({"name": "azure-auth", "secret": {"secretName": args.azure_secret, "defaultMode": 0o440}})

    items = [
        resource("v1", "ServiceAccount"),
        resource("rbac.authorization.k8s.io/v1", "Role", rules=[
            {"apiGroups": ["postgresql.cnpg.io"], "resources": ["clusters"],
             "resourceNames": [args.cluster], "verbs": ["get"]},
            {"apiGroups": ["postgresql.cnpg.io"], "resources": ["backups", "scheduledbackups"], "verbs": ["list"]},
        ]),
        resource("rbac.authorization.k8s.io/v1", "RoleBinding",
                 roleRef={"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": name},
                 subjects=[{"kind": "ServiceAccount", "name": name, "namespace": args.namespace}]),
        resource("v1", "ConfigMap", data={"exporter.py": exporter}),
        resource("apps/v1", "Deployment", spec={
            "replicas": 1, "selector": {"matchLabels": labels},
            "template": {"metadata": {"labels": labels, "annotations": {"checksum/exporter": checksum}}, "spec": {
                "serviceAccountName": name,
                "securityContext": {"runAsNonRoot": True, "runAsUser": 65532, "runAsGroup": 65532,
                                    "fsGroup": 65532, "seccompProfile": {"type": "RuntimeDefault"}},
                "containers": [{
                    "name": "exporter", "image": args.image, "imagePullPolicy": "IfNotPresent",
                    "args": ["python3", "-B", "/app/exporter.py"],
                    "env": [{"name": key, "value": value} for key, value in env.items()],
                    "ports": [{"name": "metrics", "containerPort": 9788}],
                    "resources": {"requests": {"cpu": "25m", "memory": "40Mi"},
                                  "limits": {"cpu": "250m", "memory": "128Mi"}},
                    "securityContext": {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True,
                                        "capabilities": {"drop": ["ALL"]}},
                    "readinessProbe": {"httpGet": {"path": "/healthz", "port": "metrics"}},
                    "livenessProbe": {"httpGet": {"path": "/healthz", "port": "metrics"},
                                      "initialDelaySeconds": 5},
                    "volumeMounts": mounts,
                }],
                "volumes": volumes,
            }},
        }),
        {
            **resource("v1", "Service", spec={"selector": labels, "ports": [
                {"name": "metrics", "port": 9788, "targetPort": "metrics"},
            ]}),
            # Kubelet exports Service names as environment variables. Names
            # starting with pgbackrest would look like pgBackRest options.
            "metadata": {**metadata, "name": f"postgres-{name}", "labels": metrics_labels},
        },
        {
            **resource("monitoring.coreos.com/v1", "ServiceMonitor", spec={
                "selector": {"matchLabels": metrics_labels},
                "endpoints": [{"port": "metrics", "path": "/metrics", "interval": "30s",
                               "scrapeTimeout": "8s", "honorLabels": True}],
            }),
            "metadata": {**metadata, "labels": {**labels, **({"release": args.prometheus_release}
                                                            if args.prometheus_release else {})}},
        },
    ]
    if not args.exporter_only:
        content = dashboard(args.uid, args.title, args.datasource, args.namespace, args.cluster)
        items.append({
            "apiVersion": "v1", "kind": "ConfigMap",
            "metadata": {"name": args.dashboard_configmap, "namespace": args.monitoring_namespace,
                         "labels": {"grafana_dashboard": "1"}},
            "data": {f"{args.uid}.json": json.dumps(content)},
        })
    return {"apiVersion": "v1", "kind": "List", "items": items}


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--name", default="pgbackrest-exporter")
    parser.add_argument("--image", default="python:3.12.12-alpine")
    parser.add_argument("--namespace", default="data-system")
    parser.add_argument("--cluster", required=True)
    parser.add_argument("--stanza")
    parser.add_argument("--azure-account")
    parser.add_argument("--azure-container")
    parser.add_argument("--azure-prefix")
    parser.add_argument("--azure-secret", help="Secret in the cluster namespace with a read/list SAS in its sas key")
    parser.add_argument("--monitoring-namespace", default="monitoring-system")
    parser.add_argument("--prometheus-release")
    parser.add_argument("--dashboard-configmap", default="pgbackrest-dashboard")
    parser.add_argument("--uid", default="pgbackrest-backups")
    parser.add_argument("--title", default="PostgreSQL Backups")
    parser.add_argument("--datasource", default="prometheus")
    parser.add_argument("--exporter-only", action="store_true")
    args = parser.parse_args()
    azure_settings = (args.azure_account, args.azure_container, args.azure_prefix, args.azure_secret)
    if any(azure_settings) and not all(azure_settings):
        parser.error("Supply the Azure account, container, repository prefix and SAS reference together.")
    print(json.dumps(resources(args)))
