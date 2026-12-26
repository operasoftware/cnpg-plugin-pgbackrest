# pgBackRest backup monitoring

The exporter reads CloudNativePG backup and scheduled backup objects with a
namespaced service account. It can also read the pgBackRest catalog and object
sizes from Azure Blob Storage through a read-only SAS. It does not need
repository write access or database credentials.

Render the exporter, ServiceMonitor and Grafana sidecar ConfigMap for an existing
CNPG and Prometheus Operator installation:

```sh
python3 contrib/monitoring/deployment.py \
  --namespace data-system --cluster postgres \
  --monitoring-namespace monitoring-system --prometheus-release monitoring \
  > pgbackrest-monitoring.json
kubectl apply -f pgbackrest-monitoring.json
```

For Azure, add `--azure-account ACCOUNT --azure-container CONTAINER
--azure-prefix REPOSITORY_PATH --azure-secret SECRET`. The named Secret must
contain a read/list SAS under its `sas` key. Set `--stanza` if the stanza differs
from the cluster name. Without Azure configuration, the exporter still reports
backup runs and their source split. The repository panels need Azure data.

The dashboard groups recent requests in a table and shows the latest retained
full backup, archive freshness, upload rate, and Kubernetes container resources.
Deploy a separate exporter for each cluster using distinct `--name` values.
Use `--exporter-only` on additional clusters to retain a single dashboard. The
dashboard can also be generated independently and imported into Grafana.

```sh
python3 contrib/monitoring/dashboard.py --namespace data-system --cluster postgres > dashboard.json
```

## Source measurement

A completed Opera backup can expose `sourcePrimaryBytes` and `sourceStandbyBytes`
in `Backup.status.pluginMetadata`. The exporter exposes these as
`pgbackrest_backup_run_source_bytes` by `source_role` for the 20 newest requests.
The metrics count the logical size of files newly included in the backup, using
the finalized manifest and pgBackRest's primary and standby file selection.
Files referenced from earlier backups do not count. The values sum to the
catalog's logical delta. They exclude compression and vary independently of the
amount read from the physical disk. They can therefore be compared with cAdvisor
I/O and Azure bytes without treating these measurements as interchangeable.

For a completed backup explicitly targeted at the primary, the exporter can
also use the matching catalog's logical delta when the plugin does not report
source metrics. Backups without reliable source statistics still appear in the
run table.
