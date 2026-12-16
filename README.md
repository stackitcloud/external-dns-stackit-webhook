# STACKIT Webhook – ExternalDNS

[![GoTemplate](https://img.shields.io/badge/go/template-black?logo=go)](https://github.com/golang-standards/project-layout)
[![CI](https://github.com/stackitcloud/external-dns-stackit-webhook/actions/workflows/main.yml/badge.svg)](https://github.com/stackitcloud/external-dns-stackit-webhook/actions/workflows/main.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/stackitcloud/external-dns-stackit-webhook)](https://goreportcard.com/report/github.com/stackitcloud/external-dns-stackit-webhook)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)
[![GitHub release](https://img.shields.io/github/release/stackitcloud/external-dns-stackit-webhook.svg)](https://github.com/stackitcloud/external-dns-stackit-webhook/releases)
[![Last Commit](https://img.shields.io/github/last-commit/stackitcloud/external-dns-stackit-webhook/main.svg)](https://github.com/stackitcloud/external-dns-stackit-webhook/commits/main)
[![GitHub issues](https://img.shields.io/github/issues/stackitcloud/external-dns-stackit-webhook.svg)](https://github.com/stackitcloud/external-dns-stackit-webhook/issues)
[![GitHub pull requests](https://img.shields.io/github/issues-pr/stackitcloud/external-dns-stackit-webhook.svg)](https://github.com/stackitcloud/external-dns-stackit-webhook/pulls)
[![GitHub stars](https://img.shields.io/github/stars/stackitcloud/external-dns-stackit-webhook.svg?style=social&label=Star&maxAge=2592000)](https://github.com/stackitcloud/external-dns-stackit-webhook/stargazers)
[![GitHub forks](https://img.shields.io/github/forks/stackitcloud/external-dns-stackit-webhook.svg?style=social&label=Fork&maxAge=2592000)](https://github.com/stackitcloud/external-dns-stackit-webhook/network)

ExternalDNS is a Kubernetes add-on that automates the management of DNS records for Kubernetes Services, Ingresses, and Gateway API resources across external DNS providers. This repository provides the official STACKIT DNS webhook provider so [ExternalDNS](https://github.com/kubernetes-sigs/external-dns) can manage your STACKIT DNS zones.

> **Upgrading from `v0.x`?** See [Migrating from v0.x to v1.0.0](#migrating-from-v0x-to-v100) for breaking changes and before/after examples.

## Prerequisites

- A STACKIT project with a primary STACKIT DNS zone.
- A STACKIT Service Account authorized with the **DNS Admin** role in that project.
- Authentication credentials configured via **one** of the two supported `v1.0.0` flows:
  - **Workload Identity Federation (Recommended on SKE):** Short-lived projected Kubernetes ServiceAccount tokens — no static long-lived keys to store or rotate.
  - **Service Account Key:** A STACKIT Service Account key JSON file mounted into the container under `/var/run/secrets/stackit/`.

## Kubernetes Deployment

The STACKIT webhook is distributed as a hardened, distroless (`debian13:nonroot`) multi-architecture (`linux/amd64`, `linux/arm64`) OCI image in the [GitHub Container Registry](https://github.com/stackitcloud/external-dns-stackit-webhook/pkgs/container/external-dns-stackit-webhook). It is deployed as a [sidecar container](https://kubernetes.io/docs/concepts/workloads/pods/#workload-resources-for-managing-pods) inside the ExternalDNS pod.

### Option A: Workload Identity Federation on SKE (Recommended)

With Workload Identity Federation (WIF), the webhook exchanges a short-lived, automatically rotated Kubernetes ServiceAccount JWT for a STACKIT access token.

1. Establish a federation trust relationship between your SKE cluster and your STACKIT Service Account in the STACKIT Portal (restricting `sub` to `system:serviceaccount:external-dns:external-dns` and `aud` to `sts.accounts.stackit.cloud`). See the [STACKIT Workload Identity documentation](https://docs.stackit.cloud/products/runtime/kubernetes-engine/how-tos/workload-identity/).
2. Deploy ExternalDNS with the STACKIT webhook sidecar. On SKE (or any cluster running [`stackit-pod-identity-webhook`](https://github.com/stackitcloud/stackit-pod-identity-webhook)), annotating the `ServiceAccount` automatically injects the projected OIDC token volume and `STACKIT_SERVICE_ACCOUNT_EMAIL` / `STACKIT_FEDERATED_TOKEN_FILE` environment variables:

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: external-dns
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: external-dns
  namespace: external-dns
  annotations:
    workload-identity.stackit.cloud/service-account-email: "<your-sa@sa.stackit.cloud>"
  labels:
    app.kubernetes.io/name: external-dns
    app.kubernetes.io/instance: external-dns
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: external-dns
  labels:
    app.kubernetes.io/name: external-dns
    app.kubernetes.io/instance: external-dns
rules:
  - apiGroups: [""]
    resources: ["nodes"]
    verbs: ["list", "watch"]
  - apiGroups: [""]
    resources: ["pods"]
    verbs: ["get", "watch", "list"]
  - apiGroups: [""]
    resources: ["services", "endpoints"]
    verbs: ["get", "watch", "list"]
  - apiGroups: ["discovery.k8s.io"]
    resources: ["endpointslices"]
    verbs: ["get", "watch", "list"]
  - apiGroups: ["networking.k8s.io"]
    resources: ["ingresses"]
    verbs: ["get", "watch", "list"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: external-dns-viewer
  labels:
    app.kubernetes.io/name: external-dns
    app.kubernetes.io/instance: external-dns
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: external-dns
subjects:
  - kind: ServiceAccount
    name: external-dns
    namespace: external-dns
---
apiVersion: v1
kind: Service
metadata:
  name: external-dns
  namespace: external-dns
  labels:
    app.kubernetes.io/name: external-dns
    app.kubernetes.io/instance: external-dns
spec:
  type: ClusterIP
  selector:
    app.kubernetes.io/name: external-dns
    app.kubernetes.io/instance: external-dns
  ports:
    - name: http
      port: 7979
      targetPort: http
      protocol: TCP
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: external-dns
  namespace: external-dns
  labels:
    app.kubernetes.io/name: external-dns
    app.kubernetes.io/instance: external-dns
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: external-dns
      app.kubernetes.io/instance: external-dns
  strategy:
    type: Recreate
  template:
    metadata:
      labels:
        app.kubernetes.io/name: external-dns
        app.kubernetes.io/instance: external-dns
    spec:
      serviceAccountName: external-dns
      enableServiceLinks: false
      securityContext:
        runAsNonRoot: true
        runAsUser: 65534
        runAsGroup: 65534
        fsGroup: 65534
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: external-dns
          image: registry.k8s.io/external-dns/external-dns:v0.24.0
          imagePullPolicy: IfNotPresent
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            runAsNonRoot: true
            runAsUser: 65534
            runAsGroup: 65534
            capabilities:
              drop:
                - ALL
          args:
            - --log-level=info
            - --log-format=text
            - --interval=1m
            - --source=service
            - --source=ingress
            - --policy=sync # set to upsert-only if you do not want ExternalDNS to delete records
            - --txt-owner-id=my-cluster # must be unique per cluster sharing a zone (keep 'default' or use --migrate-from-txt-owner=default when upgrading from v0.x)
            - --provider=webhook
            - --webhook-provider-read-timeout=60s
            - --webhook-provider-write-timeout=120s
          ports:
            - name: http
              protocol: TCP
              containerPort: 7979
          livenessProbe:
            failureThreshold: 2
            httpGet:
              path: /healthz
              port: http
            initialDelaySeconds: 10
            periodSeconds: 10
            successThreshold: 1
            timeoutSeconds: 5
          readinessProbe:
            failureThreshold: 6
            httpGet:
              path: /healthz
              port: http
            initialDelaySeconds: 5
            periodSeconds: 10
            successThreshold: 1
            timeoutSeconds: 5
          resources:
            requests:
              cpu: 25m
              memory: 64Mi
            limits:
              memory: 128Mi
        - name: webhook
          image: ghcr.io/stackitcloud/external-dns-stackit-webhook:v1.0.0
          imagePullPolicy: IfNotPresent
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            runAsNonRoot: true
            runAsUser: 65534
            runAsGroup: 65534
            capabilities:
              drop:
                - ALL
          args:
            - --project-id=c158c736-0300-4044-95c4-b7d404279b35 # your STACKIT project UUID
            - --auth-wif
          ports:
            - name: http-webhook
              protocol: TCP
              containerPort: 8080
          livenessProbe:
            failureThreshold: 2
            httpGet:
              path: /healthz
              port: http-webhook
            initialDelaySeconds: 10
            periodSeconds: 10
            successThreshold: 1
            timeoutSeconds: 5
          readinessProbe:
            failureThreshold: 6
            httpGet:
              path: /healthz
              port: http-webhook
            initialDelaySeconds: 5
            periodSeconds: 10
            successThreshold: 1
            timeoutSeconds: 5
          resources:
            requests:
              cpu: 25m
              memory: 64Mi
            limits:
              memory: 128Mi
```

#### Non-SKE Clusters (Manual Projected ServiceAccount Token)

If your cluster does not run `stackit-pod-identity-webhook`, mount a projected `serviceAccountToken` volume under `/var/run/secrets/` and pass `--auth-service-account-email` (and optionally `--auth-wif-token-path`):

```yaml
      volumes:
        - name: stackit-federated-token
          projected:
            sources:
              - serviceAccountToken:
                  audience: sts.accounts.stackit.cloud
                  expirationSeconds: 600
                  path: token
      containers:
        - name: webhook
          image: ghcr.io/stackitcloud/external-dns-stackit-webhook:v1.0.0
          args:
            - --project-id=c158c736-0300-4044-95c4-b7d404279b35
            - --auth-wif
            - --auth-service-account-email=<your-sa@sa.stackit.cloud>
            - --auth-wif-token-path=/var/run/secrets/stackit.cloud/serviceaccount/token
          volumeMounts:
            - name: stackit-federated-token
              mountPath: /var/run/secrets/stackit.cloud/serviceaccount
              readOnly: true
```

---

### Option B: Service Account Key

If Workload Identity Federation is not available in your cluster, mount a STACKIT Service Account key JSON as a Kubernetes Secret under `/var/run/secrets/stackit/`:

```shell
kubectl create namespace external-dns
kubectl -n external-dns create secret generic external-dns-stackit-webhook \
  --from-file=sa.json=/path/to/stackit-service-account-key.json
```

Use the same `ServiceAccount` (without the WIF annotation), `ClusterRole`, `ClusterRoleBinding`, `Service`, and `Deployment` from Option A, adding the `stackit-sa-key` volume and configuring `--auth-key-path`:

```yaml
      volumes:
        - name: stackit-sa-key
          secret:
            secretName: external-dns-stackit-webhook
            items:
              - key: sa.json
                path: sa.json
      containers:
        - name: webhook
          image: ghcr.io/stackitcloud/external-dns-stackit-webhook:v1.0.0
          # ...securityContext, ports, probes, resources as in Option A
          args:
            - --project-id=c158c736-0300-4044-95c4-b7d404279b35 # your STACKIT project UUID
            - --auth-key-path=/var/run/secrets/stackit/sa.json
          volumeMounts:
            - name: stackit-sa-key
              mountPath: /var/run/secrets/stackit
              readOnly: true
```

### Option C: Deploying with the Official ExternalDNS Helm Chart

This repository does not ship its own Helm chart, but the webhook works out of the box with the official [ExternalDNS Helm chart](https://github.com/kubernetes-sigs/external-dns/tree/master/charts/external-dns) (`v1.0.0` listens on `127.0.0.1:8888` for the webhook API and `0.0.0.0:8080` for `/healthz` and `/metrics`, matching the chart defaults with no port overrides required).

Add the official ExternalDNS Helm repository:

```shell
helm repo add external-dns https://kubernetes-sigs.github.io/external-dns/
helm repo update
```

#### Helm Values — Workload Identity Federation on SKE (Recommended)

Save as `values-wif.yaml`:

```yaml
policy: sync # set to upsert-only to prevent record deletion
txtOwnerId: my-cluster # must be unique per cluster sharing a zone (keep 'default' or set extraArgs.migrate-from-txt-owner=default when upgrading from v0.x)
sources:
  - service
  - ingress

extraArgs:
  webhook-provider-read-timeout: 60s
  webhook-provider-write-timeout: 120s

serviceAccount:
  annotations:
    workload-identity.stackit.cloud/service-account-email: "<your-sa@sa.stackit.cloud>"

provider:
  name: webhook
  webhook:
    image:
      repository: ghcr.io/stackitcloud/external-dns-stackit-webhook
      tag: v1.0.0
      pullPolicy: IfNotPresent
    args:
      - --project-id=c158c736-0300-4044-95c4-b7d404279b35 # your STACKIT project UUID
      - --domain-filter=example.runs.onstackit.cloud # optional
      - --auth-wif
    securityContext:
      allowPrivilegeEscalation: false
      readOnlyRootFilesystem: true
      runAsNonRoot: true
      runAsUser: 65534
      runAsGroup: 65534
      capabilities:
        drop:
          - ALL
    resources:
      requests:
        cpu: 25m
        memory: 64Mi
      limits:
        memory: 128Mi
```

Install the chart:

```shell
helm upgrade --install external-dns external-dns/external-dns \
  --namespace external-dns \
  --create-namespace \
  --values values-wif.yaml
```

#### Helm Values — Service Account Key

Create the Secret first:

```shell
kubectl create namespace external-dns
kubectl -n external-dns create secret generic external-dns-stackit-webhook \
  --from-file=sa.json=/path/to/stackit-service-account-key.json
```

Save as `values-sa-key.yaml`:

```yaml
policy: sync # set to upsert-only to prevent record deletion
txtOwnerId: my-cluster # must be unique per cluster sharing a zone (keep 'default' or set extraArgs.migrate-from-txt-owner=default when upgrading from v0.x)
sources:
  - service
  - ingress

extraArgs:
  webhook-provider-read-timeout: 60s
  webhook-provider-write-timeout: 120s

extraVolumes:
  - name: stackit-sa-key
    secret:
      secretName: external-dns-stackit-webhook
      items:
        - key: sa.json
          path: sa.json

provider:
  name: webhook
  webhook:
    image:
      repository: ghcr.io/stackitcloud/external-dns-stackit-webhook
      tag: v1.0.0
      pullPolicy: IfNotPresent
    args:
      - --project-id=c158c736-0300-4044-95c4-b7d404279b35 # your STACKIT project UUID
      - --domain-filter=example.runs.onstackit.cloud # optional
      - --auth-key-path=/var/run/secrets/stackit/sa.json
    extraVolumeMounts:
      - name: stackit-sa-key
        mountPath: /var/run/secrets/stackit
        readOnly: true
    securityContext:
      allowPrivilegeEscalation: false
      readOnlyRootFilesystem: true
      runAsNonRoot: true
      runAsUser: 65534
      runAsGroup: 65534
      capabilities:
        drop:
          - ALL
    resources:
      requests:
        cpu: 25m
        memory: 64Mi
      limits:
        memory: 128Mi
```

Install the chart:

```shell
helm upgrade --install external-dns external-dns/external-dns \
  --namespace external-dns \
  --values values-sa-key.yaml
```

## Configuration

The STACKIT webhook can be configured using CLI flags or equivalent uppercase environment variables (`-` replaced by `_`).

### Authentication Options (Choose Exactly One)

You **must** explicitly choose either Workload Identity Federation or a Service Account key. There is no implicit fallback, and mixing options from both flows is rejected at startup.

| Flag | Environment Variable | Required | Description |
| --- | --- | --- | --- |
| `--auth-wif` | `AUTH_WIF` | One of `--auth-wif` or `--auth-key-path` | Enables Workload Identity Federation authentication. Mutually exclusive with `--auth-key-path`. |
| `--auth-service-account-email` | `AUTH_SERVICE_ACCOUNT_EMAIL` | Required with `--auth-wif` (falls back to `STACKIT_SERVICE_ACCOUNT_EMAIL`) | STACKIT Service Account email to impersonate via WIF. Automatically injected on SKE by `stackit-pod-identity-webhook`. |
| `--auth-wif-token-path` | `AUTH_WIF_TOKEN_PATH` | Optional (requires `--auth-wif`) | Custom path to the projected OIDC token file. Must be a clean absolute path under `/var/run/secrets/`. Defaults to `STACKIT_FEDERATED_TOKEN_FILE` or `/var/run/secrets/stackit.cloud/serviceaccount/token`. |
| `--auth-key-path` | `AUTH_KEY_PATH` | One of `--auth-wif` or `--auth-key-path` | Path to the mounted STACKIT Service Account key JSON file. Must be a clean absolute path under `/var/run/secrets/stackit/` (e.g. `/var/run/secrets/stackit/sa.json`). Mutually exclusive with `--auth-wif`. |

### General Options

| Flag | Environment Variable | Default | Description |
| --- | --- | --- | --- |
| `--project-id` | `PROJECT_ID` | *(required)* | STACKIT project UUID owning the DNS zones. |
| `--base-url` | `BASE_URL` | `https://dns.api.stackit.cloud` | STACKIT DNS API base URL. Must use `https` and match an official STACKIT production or QA DNS endpoint (`https://dns.api[.<region>][.qa].stackit.cloud`). |
| `--token-url` | `TOKEN_URL` | SDK default | Optional override for the STACKIT token endpoint. Must use `https` and match an official STACKIT production or QA token endpoint (`https://service-account.api[.<region>][.qa].stackit.cloud/token` or `https://accounts[.qa].stackit.cloud/oauth/v2/token` for SA keys; `https://accounts[.qa].stackit.cloud/oauth/v2/token` for WIF). |
| `--api-host` | `API_HOST` | `127.0.0.1` | Bind address for the ExternalDNS webhook API server (`/`, `/records`, `/adjustendpoints`). Kept on pod loopback by default so other pods cannot mutate DNS records. |
| `--api-port` | `API_PORT` | `8888` | TCP port the webhook API server listens on (`1`–`65535`). |
| `--metrics-host` | `METRICS_HOST` | `0.0.0.0` | Bind address for the exposed health (`/healthz`) and Prometheus metrics (`/metrics`) server. |
| `--metrics-port` | `METRICS_PORT` | `8080` | TCP port the health and metrics server listens on (`1`–`65535`). Must differ from `--api-port`. Matches the ExternalDNS webhook specification and upstream `external-dns` Helm chart defaults. Set `enableServiceLinks: false` on your Pod spec if a Kubernetes `Service` named `metrics` exists in the same namespace (to avoid Kubernetes injecting `METRICS_PORT=tcp://...`). |
| `--worker` | `WORKER` | `10` | Number of concurrent API workers (`1`–`100`). Avoid excessive values to prevent `429 Too Many Requests` responses. |
| `--domain-filter` | `DOMAIN_FILTER` | `[]` | Restricts managed DNS zones to matching domain names (repeatable flag, or comma-separated via `DOMAIN_FILTER`). |
| `--dry-run` | `DRY_RUN` | `false` | Logs planned DNS mutations without calling write endpoints. |
| `--log-level` | `LOG_LEVEL` | `info` | Structured JSON log level: `debug`, `info`, `warn`, or `error`. |

## Migrating from v0.x to v1.0.0

Version `1.0.0` introduces security hardening, Workload Identity Federation support, strict configuration validation, and correctness fixes. Review every breaking change below before upgrading.

### 1. Static bearer token authentication (`--auth-token` / `AUTH_TOKEN`) removed

Static bearer tokens are no longer supported. Migrate to Workload Identity Federation (`--auth-wif`) or a mounted Service Account key (`--auth-key-path`).

**Before (`v0.x`):**
```yaml
          args:
            - --project-id=c158c736-0300-4044-95c4-b7d404279b35
          env:
            - name: AUTH_TOKEN
              valueFrom:
                secretKeyRef:
                  name: external-dns-stackit-webhook
                  key: token
```

**After (`v1.0.0` — WIF on SKE):**
```yaml
          args:
            - --project-id=c158c736-0300-4044-95c4-b7d404279b35
            - --auth-wif
```

*(Ensure the pod's `ServiceAccount` has the `workload-identity.stackit.cloud/service-account-email` annotation, or use `--auth-key-path=/var/run/secrets/stackit/sa.json` with a mounted Service Account key Secret.)*

### 2. Strict path restriction for `--auth-key-path` (`AUTH_KEY_PATH`)

Service Account key files must now be mounted at a clean absolute path under `/var/run/secrets/stackit/` (path traversal segments such as `..` are rejected).

**Before (`v0.x`):**
```yaml
          args:
            - --auth-key-path=/etc/stackit/sa.json
          volumeMounts:
            - name: stackit-sa-key
              mountPath: /etc/stackit
              readOnly: true
```

**After (`v1.0.0`):**
```yaml
          args:
            - --auth-key-path=/var/run/secrets/stackit/sa.json
          volumeMounts:
            - name: stackit-sa-key
              mountPath: /var/run/secrets/stackit
              readOnly: true
```

### 3. Strict endpoint validation for `--base-url` and `--token-url`

- `--base-url` (`BASE_URL`) only accepts `https://` URLs targeting official STACKIT production or QA DNS API hosts (`https://dns.api[.<region>][.qa].stackit.cloud`).
- `--token-url` (`TOKEN_URL`) only accepts `https://` URLs targeting official STACKIT production or QA token endpoints (`https://service-account.api[.<region>][.qa].stackit.cloud/token` or `https://accounts[.qa].stackit.cloud/oauth/v2/token` for SA keys; `https://accounts[.qa].stackit.cloud/oauth/v2/token` for WIF).
- Plain `http://` URLs, custom ports, embedded credentials, query parameters, and arbitrary external hosts are rejected at startup.

### 4. Stricter startup validation for runtime flags

The webhook now fails fast on invalid configuration instead of silently falling back or deadlocking:
- `--project-id` (`PROJECT_ID`) must be a valid UUID.
- `--worker` (`WORKER`) must be between `1` and `100`.
- `--api-port` (`API_PORT`) must be a valid TCP port (`1`–`65535`).
- `--log-level` (`LOG_LEVEL`) must be one of `debug`, `info`, `warn`, or `error`.

### 5. Dedicated port `8080` for `/healthz` and `/metrics` & localhost-only webhook API (`127.0.0.1:8888`)

In accordance with the [ExternalDNS Webhook Provider specification](https://kubernetes-sigs.github.io/external-dns/latest/docs/tutorials/webhook-provider/) and the upstream `external-dns` Helm chart defaults:
- The webhook provider API (`/`, `/records`, `/adjustendpoints`) now binds to `127.0.0.1:8888` by default (`--api-host` / `--api-port`) so it is reachable only from the `external-dns` container in the same pod.
- Operational endpoints (`/healthz` and `/metrics`) are now served on a separate exposed listener at `0.0.0.0:8080` by default (`--metrics-host` / `--metrics-port`).

Update your `webhook` container port and liveness/readiness probes from `8888` to `8080`:

**Before (`v0.x`):**
```yaml
          ports:
            - name: http
              containerPort: 8888
          livenessProbe:
            httpGet:
              path: /healthz
              port: http
```

**After (`v1.0.0`):**
```yaml
          ports:
            - name: http-webhook
              containerPort: 8080
          livenessProbe:
            httpGet:
              path: /healthz
              port: http-webhook
```

*(If you previously used the `v0.x` workaround with the official ExternalDNS Helm chart — setting `API_PORT=8080` and `extraArgs.webhook-provider-url: http://localhost:8080` — remove both overrides when upgrading to `v1.0.0` so `API_PORT` does not collide with `METRICS_PORT=8080`. See [Option C: Deploying with the Official ExternalDNS Helm Chart](#option-c-deploying-with-the-official-externaldns-helm-chart).)*

### 6. Removed `/pprof` endpoints and sanitized HTTP error responses

- Unauthenticated `/pprof/*` profiling endpoints have been removed from the webhook HTTP server.
- Error responses returned to ExternalDNS now use stable, sanitized messages while full upstream error details are emitted only in structured server-side JSON logs.
- JSON webhook responses now consistently emit `Content-Type: application/external.dns.webhook+json;version=1`.

### 7. DNS target trailing-dot normalization and strict label-boundary zone/filter matching

- `CNAME`, `MX`, `SRV`, and `NS` record targets are automatically normalized with a trailing dot (`.`).
- Zone matching and `--domain-filter` now enforce DNS label boundaries (case-insensitive exact match or `.<zone>` suffix) instead of substring matching. Partial substring filters such as `--domain-filter=example` no longer match `my-example.com` — specify full zone/domain names such as `example.com`.

### 8. Per-architecture Docker tags removed (`<tag>-amd64`, `<tag>-arm64`)

Container images are now published as a unified multi-platform OCI Image Index (`linux/amd64` and `linux/arm64`) directly under `:v1.0.0` and `:latest`. Separate `<tag>-amd64` and `<tag>-arm64` image tags are no longer published — update any image references pinning `-amd64` or `-arm64` to use `:v1.0.0` directly.

### 9. Updated Kubernetes RBAC, namespace, `--txt-owner-id`, and webhook timeouts

- **Preserve TXT record ownership (`--txt-owner-id`) and remove old `default` Deployment:** The `v0.x` README deployed ExternalDNS in the `default` namespace without `--txt-owner-id` (which defaulted to `default`), whereas the `v1.0.0` examples deploy in the `external-dns` namespace with `--txt-owner-id=my-cluster`. Copying the new manifest directly without migrating ownership will orphan existing DNS records and leave two ExternalDNS deployments running concurrently. When upgrading from a `v0.x` README deployment:
  1. Either keep `--txt-owner-id=default`, **or** pass `--migrate-from-txt-owner=default` alongside your new `--txt-owner-id=<new-id>` so ExternalDNS adopts existing TXT ownership records before removing `--migrate-from-txt-owner`.
  2. Delete the old `external-dns` Deployment in the `default` namespace (`kubectl -n default delete deployment external-dns`) if you move to the `external-dns` namespace.
- **Increase ExternalDNS webhook timeouts for large syncs:** ExternalDNS defaults to `--webhook-provider-read-timeout=5s` and `--webhook-provider-write-timeout=10s`, which can cause ExternalDNS to exit and crash-loop during large initial syncs or migrations (~750+ records) while the webhook continues applying changes in the background. Set `--webhook-provider-read-timeout=60s` and `--webhook-provider-write-timeout=120s` on the `external-dns` container as shown in [Kubernetes Deployment](#kubernetes-deployment).
- **Updated Kubernetes RBAC and security context:** Remove the deprecated `extensions` API group from your `ClusterRole` (keep `networking.k8s.io`), add `discovery.k8s.io/endpointslices` when using ExternalDNS `v0.19+` / `v0.24.0`, and set `enableServiceLinks: false`, `allowPrivilegeEscalation: false`, and `seccompProfile: { type: RuntimeDefault }` as shown in [Kubernetes Deployment](#kubernetes-deployment).

## FAQ

### 1. Issue with Creating a Service using an ExternalDNS Annotation

If your zone is `example.runs.onstackit.cloud` and you create a Service with the apex hostname:

```yaml
apiVersion: v1
kind: Service
metadata:
  annotations:
    external-dns.kubernetes.io/hostname: example.runs.onstackit.cloud
  name: traefik
  namespace: traefik
spec:
  type: LoadBalancer
  externalTrafficPolicy: Local
  ipFamilyPolicy: SingleStack
  ipFamilies:
    - IPv4
  ports:
    - name: web
      port: 80
      protocol: TCP
      targetPort: web
    - name: websecure
      port: 443
      protocol: TCP
      targetPort: websecure
  selector:
    app.kubernetes.io/name: traefik
    app.kubernetes.io/instance: traefik-traefik
```

**Why isn't it working?**

**Answer**: ExternalDNS attempts to create an ownership TXT record named `a-example.runs.onstackit.cloud` (when using the default TXT prefix), which falls outside the zone `example.runs.onstackit.cloud` and is rejected. Use a hostname inside the zone such as `traefik.example.runs.onstackit.cloud`, or configure `--txt-suffix` instead of a TXT prefix.

### 2. Issues with Creating Ingresses Outside the Configured Zone

For a project containing only the zone `example.runs.onstackit.cloud`, suppose you create an Ingress referencing both `test.example.runs.onstackit.cloud` and `test.example.stackit.rocks`:

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: example-ingress-external-dns
  namespace: default
spec:
  ingressClassName: traefik
  rules:
    - host: test.example.runs.onstackit.cloud
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: example
                port:
                  number: 80
    - host: test.example.stackit.rocks
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: example
                port:
                  number: 80
```

**Why isn't it working?**

**Answer**: ExternalDNS attempts to create a record set for `test.example.stackit.rocks`, which fails because the zone `example.stackit.rocks` does not exist in your STACKIT project.

There are two fixes:
- Add the zone `example.stackit.rocks` to the STACKIT project, or
- Scope synchronization with `--domain-filter="example.runs.onstackit.cloud"` so the webhook ignores hosts outside that zone.

## Development

Run the app locally (ensure your Service Account key is placed under `/var/run/secrets/stackit/` or run via Kind/Docker):

```bash
export BASE_URL="https://dns.api.stackit.cloud"
export PROJECT_ID="c158c736-0300-4044-95c4-b7d404279b35"
export AUTH_KEY_PATH="/var/run/secrets/stackit/sa.json"

make run
```

Lint the code:

```bash
make lint
```

Run unit tests:

```bash
make test
```

### E2E Testing

End-to-end integration tests are orchestrated using [Kuttl](https://kuttl.dev/) against a dynamically created [Kind](https://kind.sigs.k8s.io/) cluster. The suite builds the webhook container, deploys it with hardened pod security contexts alongside ExternalDNS, and verifies real DNS record creation, update, deletion (`A`, `AAAA`, `CNAME`), and domain filtering directly against STACKIT authoritative nameservers.

To run the E2E suite locally (requires Docker, `kind`, `kubectl`, `kubectl-kuttl`, and `dig`):

```bash
make test-e2e-local \
  PROJECT_ID="your-project-uuid" \
  ZONE_NAME="your.test.zone.cloud" \
  AUTH_KEY_PATH="/absolute/path/to/your/sa.json"
```
