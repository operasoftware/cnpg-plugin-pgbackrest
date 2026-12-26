"""Expose pgBackRest Backup objects and optional Azure repository metrics."""

from collections import Counter
from configparser import ConfigParser
from datetime import datetime
from email.utils import parsedate_to_datetime
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import ssl
from threading import Thread
import time
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen
import xml.etree.ElementTree as ET

CLUSTER = os.environ["CNPG_CLUSTER"]
NAMESPACE = os.environ.get("CNPG_NAMESPACE", "data-system")
STANZA = os.environ.get("PGBACKREST_STANZA", CLUSTER)
ACCOUNT = os.environ.get("AZURE_STORAGE_ACCOUNT")
PREFIX = os.environ.get("AZURE_PREFIX", "").strip("/")
SERVICE_ACCOUNT = Path("/var/run/secrets/kubernetes.io/serviceaccount")
KUBE_TLS = ssl.create_default_context(cafile=str(SERVICE_ACCOUNT / "ca.crt"))
WAL_SEGMENT = re.compile(r"/[0-9A-F]{24}-[0-9a-f]{40}(?:\.[a-z0-9]+)?$")
STATUSES = ("pending", "started", "running", "completed", "failed", "walArchivingFailing")
ACTIVE_PHASES = {"pending", "started", "running"}
cache = {"catalog": {}, "azure": [], "cnpg": []}


def metric(name, value, **labels):
    labels = {"namespace": NAMESPACE, "cluster": CLUSTER, **labels}
    selectors = ",".join(f"{key}={json.dumps(str(label))}" for key, label in labels.items())
    return f"pgbackrest_{name}{{{selectors}}} {value}"


def epoch(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00")).timestamp() if value else 0


def kubernetes(resource):
    request = Request(
        f"https://kubernetes.default.svc/apis/postgresql.cnpg.io/v1/namespaces/{NAMESPACE}/{resource}",
        headers={"Authorization": "Bearer " + (SERVICE_ACCOUNT / "token").read_text().strip()},
    )
    with urlopen(request, context=KUBE_TLS, timeout=8) as response:
        return json.load(response)


def backup_type(spec):
    parameters = (spec.get("pluginConfiguration") or {}).get("parameters") or {}
    return parameters.get("type") or parameters.get("backupType") or "full"


def match_catalog(catalog, label, kind, requested, stopped):
    if label:
        return catalog.get(label)
    if not stopped:
        return None
    matches = [
        entry for entry in catalog.values()
        if entry["backup-type"] == kind
        and requested <= entry["backup-timestamp-start"] <= stopped
        and entry["backup-timestamp-stop"] <= stopped + 5
    ]
    return matches[0] if len(matches) == 1 else None


def run_metrics(backup, catalog):
    spec, metadata = backup["spec"], backup["metadata"]
    status = backup.get("status") or {}
    backup_name = metadata["name"]
    phase = status.get("phase") or "pending"
    kind = backup_type(spec)
    requested = epoch(metadata["creationTimestamp"])
    start = epoch(status.get("startedAt"))
    stop = epoch(status.get("stoppedAt"))
    label = status.get("backupId") or ""
    if not label and status.get("backupName") in catalog:
        label = status["backupName"]
    run = match_catalog(catalog, label, kind, requested, stop) if phase == "completed" else None
    if run:
        start = run["backup-timestamp-start"]
        stop = run["backup-timestamp-stop"]
    duration = (stop or time.time()) - (start or requested)

    instance = (status.get("instanceID") or {}).get("podName", "")
    plugin_data = status.get("pluginMetadata") or {}
    if plugin_data.get("sourceStandbyBytes", "").isdigit() and int(plugin_data["sourceStandbyBytes"]) > 0:
        source = "standby"
    elif plugin_data.get("sourcePrimaryBytes", "").isdigit() or spec.get("target") == "primary":
        source = "primary"
    else:
        source = ""
    metrics = [metric(
        "backup_run_requested_timestamp_seconds", requested, backup=backup_name, phase=phase,
        type=kind, pod=instance, source_role=source, target=spec.get("target", ""),
    )]
    if start or stop or phase in ACTIVE_PHASES:
        metrics.append(metric("backup_run_duration_seconds", max(duration, 0), backup=backup_name))
    if run:
        for field, key in [
            ("logical", "backup-info-size-delta"),
            ("uploaded", "backup-info-repo-size-delta"),
        ]:
            if key in run:
                metrics.append(metric(f"backup_run_{field}_bytes", run[key], backup=backup_name))
    measured_sources = {
        role: int(plugin_data[key])
        for role, key in [("primary", "sourcePrimaryBytes"), ("standby", "sourceStandbyBytes")]
        if plugin_data.get(key, "").isdigit()
    }
    if not measured_sources and run and spec.get("target") == "primary":
        if "backup-info-size-delta" in run:
            measured_sources = {"primary": run["backup-info-size-delta"], "standby": 0}
    for role, value in measured_sources.items():
        metrics.append(metric("backup_run_source_bytes", value, backup=backup_name, source_role=role))
    return metrics


def kube_metrics():
    cluster = kubernetes(f"clusters/{CLUSTER}")
    status = cluster.get("status") or {}
    configs = cluster["spec"].get("plugins") or []
    wal_enabled = any(item.get("enabled", True) and item.get("isWALArchiver") for item in configs)
    conditions = {item["type"]: item["status"] for item in status.get("conditions", [])}
    metrics = [
        metric("wal_archiver_enabled", int(wal_enabled)),
        metric("wal_archiver_healthy", int(wal_enabled and conditions.get("ContinuousArchiving") == "True")),
        metric("primary_instance_info", 1, pod=status.get("currentPrimary") or ""),
    ]
    backups = [item for item in kubernetes("backups")["items"] if item["spec"]["cluster"]["name"] == CLUSTER]
    counts = Counter((item.get("status") or {}).get("phase") or "pending" for item in backups)
    for phase in STATUSES:
        metrics.append(metric("backup_runs", counts.get(phase, 0), phase=phase))
    latest = sorted(backups, key=lambda item: item["metadata"]["creationTimestamp"], reverse=True)[:20]
    catalog = cache["catalog"]
    for backup in latest:
        metrics.extend(run_metrics(backup, catalog))

    schedules = kubernetes("scheduledbackups")["items"]
    for schedule in schedules:
        spec = schedule["spec"]
        if spec["cluster"]["name"] != CLUSTER:
            continue
        labels = {"schedule": schedule["metadata"]["name"], "type": backup_type(spec)}
        metrics.append(metric("backup_schedule_enabled", int(not spec.get("suspend", False)), **labels))
        upcoming = (schedule.get("status") or {}).get("nextScheduleTime")
        if upcoming and not spec.get("suspend", False):
            metrics.append(metric("backup_next_schedule_timestamp_seconds", epoch(upcoming), **labels))
    return metrics


def azure_get(path, params=None):
    sas = Path(os.environ.get("AZURE_SAS_FILE", "/var/run/backup-auth/sas")).read_text().strip().lstrip("?")
    query = "&" + urlencode(params) if params else ""
    container = os.environ["AZURE_CONTAINER"]
    request = Request(
        f"https://{ACCOUNT}.blob.core.windows.net/{container}{path}?{sas}{query}",
        headers={"x-ms-version": "2023-11-03"},
    )
    return urlopen(request, timeout=20)


def blob_pages():
    marker = ""
    while True:
        with azure_get("", {
            "restype": "container", "comp": "list", "prefix": f"{PREFIX}/", "marker": marker,
        }) as response:
            root = ET.parse(response).getroot()
        yield from root.findall("./Blobs/Blob")
        marker = root.findtext("NextMarker")
        if not marker:
            return


def azure_metrics():
    totals = Counter()
    latest_wal = 0
    for blob in blob_pages():
        name = blob.findtext("Name")
        kind = name[len(PREFIX) + 1:].split("/", 1)[0]
        if kind not in {"archive", "backup"}:
            continue
        totals[kind] += int(blob.findtext("./Properties/Content-Length", "0"))
        if kind == "archive" and WAL_SEGMENT.search(name):
            modified = parsedate_to_datetime(blob.findtext("./Properties/Last-Modified")).timestamp()
            latest_wal = max(latest_wal, modified)

    metrics = [metric("latest_wal_blob_timestamp_seconds", latest_wal)]
    metrics.extend(metric("repository_bytes", totals[kind], kind=kind) for kind in ("archive", "backup"))
    info = ConfigParser(interpolation=None, strict=False)
    info.optionxform = str
    try:
        with azure_get(f"/{PREFIX}/backup/{STANZA}/backup.info") as response:
            info.read_string(response.read().decode())
    except HTTPError as error:
        if error.code != 404:
            raise
    catalog = {}
    if info.has_section("backup:current"):
        catalog = {label: json.loads(raw) for label, raw in info["backup:current"].items()}
    cache["catalog"] = catalog

    latest = {}
    for entry in catalog.values():
        kind = entry["backup-type"]
        stop = entry["backup-timestamp-stop"]
        if kind not in latest or stop > latest[kind]:
            latest[kind] = stop
    metrics.extend(metric("backup_last_success_timestamp_seconds", when, type=kind) for kind, when in latest.items())
    return metrics


def collect(source, create_metrics, interval):
    latest = []
    while True:
        try:
            latest = create_metrics() + [metric("collection_timestamp_seconds", time.time(), source=source)]
            cache[source] = latest + [metric("collector_ok", 1, source=source)]
        except Exception as error:
            print(f"{source} collection failed: {type(error).__name__} {getattr(error, 'code', '')}", flush=True)
            cache[source] = latest + [metric("collector_ok", 0, source=source)]
        time.sleep(interval)


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path not in {"/metrics", "/healthz"}:
            self.send_error(404)
            return
        body = "ok\n" if self.path == "/healthz" else "\n".join(cache["azure"] + cache["cnpg"]) + "\n"
        self.send_response(200)
        self.send_header("Content-Type", "text/plain; version=0.0.4")
        self.end_headers()
        self.wfile.write(body.encode())

    def log_message(self, _format, *_args):
        return


if __name__ == "__main__":
    Thread(target=collect, args=("cnpg", kube_metrics, 15), daemon=True).start()
    if ACCOUNT:
        if not PREFIX:
            raise SystemExit("AZURE_PREFIX must point to a repository prefix")
        Thread(target=collect, args=("azure", azure_metrics, 60), daemon=True).start()
    ThreadingHTTPServer(("0.0.0.0", 9788), Handler).serve_forever()
