# Switchyard Helm chart

Deploys the Switchyard gateway and, optionally, its admin console.
PostgreSQL and Redis are not part of the chart: point the gateway at managed services or at
their own releases.

```bash
# From a clone; tagged releases also publish the chart to oci://ghcr.io/sadisticgg/charts/switchyard
helm install switchyard deploy/helm/switchyard
helm test switchyard
```

With the default values the gateway runs mock providers and needs no secrets or storage, which
is enough to try it on any cluster. For a real deployment start from
[`values-production.yaml`](values-production.yaml).

## Configuration

`config` is the gateway's YAML config, rendered into a ConfigMap as is; see
[configs/example.yaml](../../../configs/example.yaml) for every option. Pods restart when it changes.

Secrets are environment variables the config refers to by name (`api_key_env`,
`postgres_dsn_env`, `redis_password_env`, `admin_token_env`). Either:

```yaml
secrets:
  existingSecret: switchyard-env    # created by you, External Secrets, Sealed Secrets...
```

or, for a quick test, let the chart create the Secret:

```yaml
secrets:
  values:
    SWITCHYARD_ADMIN_TOKEN: change-me
    OPENAI_API_KEY: sk-...
```

| Value | Default | |
|---|---|---|
| `replicaCount` | `2` | Ignored when `autoscaling.enabled` |
| `image.repository` / `image.tag` | `ghcr.io/sadisticgg/switchyard` / appVersion | |
| `autoscaling.*` | off | HPA on CPU |
| `podDisruptionBudget.enabled` | `true` | `minAvailable: 1` |
| `serviceMonitor.enabled` | `false` | Needs the Prometheus Operator |
| `ingress.*` | off | For streaming, turn proxy buffering off (see production values) |
| `console.enabled` | `true` | Admin console Deployment and Service |
| `console.sessionSecret` | generated | 32+ characters; kept across upgrades when generated |
| `console.existingSecret` | | Secret with key `SESSION_SECRET` |
| `console.insecureCookies` | `false` | Only for consoles served over plain http |
| `console.ingress.*` | off | |

The console signs in with the gateway's admin token, so it is useful only when
`config.auth.enabled` is true and `SWITCHYARD_ADMIN_TOKEN` is set.

## What the chart does for you

- **Graceful rollouts**: a 5 s `preStop` pause lets endpoints drop the pod before the gateway
  stops accepting requests; it then drains in-flight requests and streams
  (`server.shutdown_timeout`), within a 30 s grace period.
- **Probes**: liveness on `/healthz`; readiness on `/readyz`, which fails while PostgreSQL or
  Redis is unreachable, so traffic moves to healthy pods.
- **Restricted security**: non-root, read-only root filesystem, no capabilities, seccomp
  `RuntimeDefault`, no service account token.
- **Config and secret checksums** in pod annotations, so `helm upgrade` rolls pods on change.
