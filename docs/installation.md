# Kubernetes installation

The plugin needs the main Argo Rollouts controller to work. You need to have both installed in order to perform progressive delivery
scenarios using your Kubernetes API Gateway implementation.

## Installing the Argo Rollouts controller

First get the core Argo Rollouts controller in your cluster.

Follow the [official instructions](https://argo-rollouts.readthedocs.io/en/stable/installation/) to install Argo Rollouts.

Optionally install the [Argo Rollouts CLI](https://argoproj.github.io/argo-rollouts/features/kubectl-plugin/) in order to control Rollouts from your terminal.

## Installing the plugin via HTTP(S)

To install the plugin create a configmap with the following syntax:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: argo-rollouts-config # must be named like this
  namespace: argo-rollouts # must be in this namespace
data:
  trafficRouterPlugins: |-
    - name: "argoproj-labs/gatewayAPI"
      location: "https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/releases/download/<version>/gatewayapi-plugin-<arch>"
```

You can find the available versions and architectures at the [Releases page](https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/releases).

For example for a Linux/x86 cluster save the following in a file of your choosing e.g. `gateway-plugin.yml`.

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: argo-rollouts-config # must be named like this
  namespace: argo-rollouts # must be in this namespace
data:
  trafficRouterPlugins: |-
    - name: "argoproj-labs/gatewayAPI"
      location: "https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/releases/download/v0.4.0/gatewayapi-plugin-linux-amd64"
```

Deploy this file with `kubectl apply -f gateway-plugin.yml -n argo-rollouts`. You can also use [Argo CD](https://argoproj.github.io/cd/) or any other Kubernetes deployment method that you prefer.

## Installing the plugin via init containers

Use the [Argo Rollouts Helm chart](https://argoproj.github.io/argo-helm/) and change the [default values](https://artifacthub.io/packages/helm/argo/argo-rollouts):

```yaml
controller:
    initContainers:                                   
      - name: copy-gwapi-plugin
        image: ghcr.io/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi:<version>
        command: ["/bin/sh", "-c"]                    
        args:
          - cp /bin/rollouts-plugin-trafficrouter-gatewayapi /plugins
        volumeMounts:                                 
          - name: gwapi-plugin
            mountPath: /plugins
    trafficRouterPlugins:
      - name: argoproj-labs/gatewayAPI
        location: "file:///plugins/rollouts-plugin-trafficrouter-gatewayapi"
    volumes:                                           
      - name: gwapi-plugin
        emptyDir: {}
    volumeMounts:                                      
      - name: gwapi-plugin
        mountPath: /plugins
```        

Replace `<version>` with one of the tags from the [Releases page](https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/releases). The image tags match the release tags, including the `v` prefix, and are available from `v0.4.1` onwards.
We publish [container images](https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/pkgs/container/rollouts-plugin-trafficrouter-gatewayapi) for both ARM and x86.

For more installation options see the [Plugin documentation](https://argoproj.github.io/argo-rollouts/features/traffic-management/plugins/) at the main Argo Rollouts site.

## Verifying the plugin

Container images are signed with [cosign](https://github.com/sigstore/cosign) when they are published, using GitHub's OIDC identity for this repository's publish workflow. The publish workflow refuses to publish over a version tag that already exists, but GitHub packages have no immutable tags, so pin the digest you verified rather than relying on the tag.

Get the digest of the version you want:

```
docker buildx imagetools inspect ghcr.io/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi:v0.18.0
```

Verify that the digest was signed by the publish workflow for that exact release tag:

```
cosign verify \
  ghcr.io/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi@sha256:<digest> \
  --certificate-identity https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/.github/workflows/docker-publish.yaml@refs/tags/v0.18.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Change `v0.18.0` in the identity to the release you are installing. A digest signed for a different release fails this check.

Then use the digest instead of the tag in the init container, so the image can't change under you:

```yaml
        image: ghcr.io/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi@sha256:<digest>
```

When you install the plugin over HTTP(S), add the binary's SHA-256 checksum to the plugin entry. Argo Rollouts checks the downloaded file against it. This needs Argo Rollouts v1.7.0 or later: earlier versions compute the checksum incorrectly ([argo-rollouts#3519](https://github.com/argoproj/argo-rollouts/issues/3519)), so a correct value is rejected and the plugin isn't installed.

```yaml
    - name: "argoproj-labs/gatewayAPI"
      location: "https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/releases/download/v0.18.0/gatewayapi-plugin-linux-amd64"
      sha256: "<sha256 of the binary>"
```

## Verifying the installation

Restart the Argo Rollouts controller so that it detects the presence of the plugin.

```
kubectl rollout restart deployment -n argo-rollouts argo-rollouts
```

Then check the controller logs. You should see a line for loading the plugin:

```
time="XXX" level=info msg="Downloading plugin argoproj-labs/gatewayAPI from: https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/releases/download/v0.4.0/gatewayapi-plugin-linux-amd64"
time="YYY" level=info msg="Download complete, it took 7.792426599s" 
```

You are now ready to use the Gateway API in your [Rollout definitions](https://argoproj.github.io/argo-rollouts/features/specification/). See also our [Quick Start Guide](quick-start.md).

## Permissions

The Plugin needs extra permissions to manage Gateway API resources, on top of the permissions needed by the main Argo Rollouts controller.

Example permissions (cluster wide) are shown below:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: argo-rollouts-gateway-api-plugin
rules:
  # Core API resources
  - apiGroups: [""]
    resources: ["services"]
    verbs: ["get"]

  # Gateway API v1 resources
  - apiGroups: ["gateway.networking.k8s.io"]
    resources: ["httproutes", "grpcroutes"]
    verbs: ["get", "list", "update", "patch"]

  # Gateway API v1alpha2 resources
  - apiGroups: ["gateway.networking.k8s.io"]
    resources: ["tcproutes", "tlsroutes"]
    verbs: ["get", "list", "update", "patch"]
```

If you only need the plugin to work in a specific namespace:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: argo-rollouts-gateway-api-plugin
  namespace: your-namespace
rules:
  # Core API resources
  - apiGroups: [""]
    resources: ["services"]
    verbs: ["get"]

  # Gateway API v1 resources
  - apiGroups: ["gateway.networking.k8s.io"]
    resources: ["httproutes", "grpcroutes"]
    verbs: ["get", "list", "update", "patch"]

  # Gateway API v1alpha2 resources
  - apiGroups: ["gateway.networking.k8s.io"]
    resources: ["tcproutes", "tlsroutes"]
    verbs: ["get", "list", "update", "patch"]
```

The plugin does NOT need permissions for:

- **Rollout resources** - The plugin does not read or modify Rollouts; that's handled by the Argo Rollouts controller
- **Gateways** - The plugin does not modify Gateway resources
- **GatewayClasses** - The plugin does not interact with GatewayClasses
- **Pods, Deployments, ReplicaSets** - The plugin does not manage workload resources
- **ConfigMaps** - The plugin no longer uses a ConfigMap for state storage
- **Delete permissions** - The plugin only adds/modifies/removes rules within routes, never deletes entire resources

If you want to further fine-tune permissions:

- [Label selector discovery](features/multiple-routes.md#automatic-route-discovery-with-label-selectors) requires `list` permissions; using explicit route names only requires `get`

## Configuration 

### Log format

By default the plugin logs in text format. To switch to JSON (useful when your log aggregation stack expects structured logs), pass `--logformat=json`:

```yaml
  trafficRouterPlugins: |-
    - name: "argoproj-labs/gatewayAPI"
      location: "https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/releases/download/vX.X.X/gatewayapi-plugin-linux-amd64"
      args:
      - "-logformat=json"
```

Note that the plugin runs as a separate process from the Argo Rollouts controller, so the log format must be configured independently for each.

### Kubernetes client tuning

The `kubeClientQPS` and `kubeClientBurst` options configure the behavior of the Kubernetes client. These
values may need to be increased if you operate Argo Rollouts in a large cluster.  These values can be specified
using the `args` block of the plugin configuration:

```yaml
  trafficRouterPlugins: |-
    - name: "argoproj-labs/gatewayAPI"
      location: "https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/releases/download/vX.X.X/gatewayapi-plugin-linux-amd64"
      args:
      - "-kubeClientQPS=40"
      - "-kubeClientBurst=80"
```

Notice that this setting applies **only** to the plugin process. The main Argo Rollouts controller is not affected (or any other additional plugins you might have already).
