# Using Amazon VPC Lattice with Argo Rollouts

This guide will describe how to use [Amazon VPC Lattice](https://aws.amazon.com/vpc/lattice/) as an implementation
for the Gateway API in order to do split traffic with Argo Rollouts. The
[AWS Gateway API Controller](https://www.gateway-api-controller.eks.aws.dev/) turns each HTTPRoute into a VPC Lattice service.

Versions used:

* Argo Rollouts [1.11.0](https://github.com/argoproj/argo-rollouts/releases/tag/v1.11.0)
* Argo Rollouts Gateway API plugin [0.18.0](https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/releases/tag/v0.18.0)
* AWS Gateway API Controller [2.3.0](https://github.com/aws/aws-application-networking-k8s/releases/tag/v2.3.0)
* Gateway API [1.5.0](https://github.com/kubernetes-sigs/gateway-api/releases/tag/v1.5.0)
* Amazon EKS 1.37

## Prerequisites

* An Amazon EKS cluster with the [Pod Identity Agent](https://docs.aws.amazon.com/eks/latest/userguide/pod-id-agent-setup.html), in a [Region that supports VPC Lattice](https://aws.amazon.com/vpc/lattice/faqs/)
* The AWS CLI, `kubectl`, `helm` and `jq`
* The [Argo Rollouts CLI](https://argo-rollouts.readthedocs.io/en/stable/features/kubectl-plugin/) for steps 6 and 7

__Note:__ The EKS cluster and VPC Lattice are charged while they exist. See [Clean up](#clean-up) when you are done.

Set these variables for your cluster:

```shell
export AWS_REGION=<region>
export CLUSTER_NAME=<cluster name>
export SERVICE_NETWORK=lattice-gateway # must match the Gateway name in step 3
```

Then look up the rest:

```shell
export ACCOUNT_ID=$(aws sts get-caller-identity --query Account --output text)
export VPC_ID=$(aws eks describe-cluster --name $CLUSTER_NAME --query cluster.resourcesVpcConfig.vpcId --output text)
export CLUSTER_SG=$(aws eks describe-cluster --name $CLUSTER_NAME --query cluster.resourcesVpcConfig.clusterSecurityGroupId --output text)
```

Install the Gateway API CRDs:

```shell
kubectl apply --server-side -f https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.5.0/standard-install.yaml
```

## Step 1 - Allow traffic and set up IAM

VPC Lattice sends traffic straight to pod IPs, so the pods must accept traffic from its managed prefix list:

```shell
export PREFIX_LIST_ID=$(aws ec2 describe-managed-prefix-lists --filters Name=prefix-list-name,Values=com.amazonaws.$AWS_REGION.vpc-lattice --query 'PrefixLists[0].PrefixListId' --output text)
aws ec2 authorize-security-group-ingress --group-id $CLUSTER_SG --ip-permissions "PrefixListIds=[{PrefixListId=$PREFIX_LIST_ID}],IpProtocol=-1"
```

__Note:__ This rule is for IPv4 pods whose nodes use the cluster security group. If your nodes use another group, set `CLUSTER_SG` to that one.

Create the namespace and service account for the controller:

```shell
kubectl apply -f https://raw.githubusercontent.com/aws/aws-application-networking-k8s/v2.3.0/files/controller-installation/deploy-namesystem.yaml
kubectl create serviceaccount gateway-api-controller -n aws-application-networking-system
```

Give it an IAM role with EKS Pod Identity:

```shell
curl -sSLO https://raw.githubusercontent.com/aws/aws-application-networking-k8s/v2.3.0/files/controller-installation/recommended-inline-policy.json

cat > trust-policy.json <<EOF
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": { "Service": "pods.eks.amazonaws.com" },
      "Action": ["sts:AssumeRole", "sts:TagSession"]
    }
  ]
}
EOF

aws iam create-role --role-name VPCLatticeControllerIAMRole --assume-role-policy-document file://trust-policy.json
aws iam put-role-policy --role-name VPCLatticeControllerIAMRole --policy-name VPCLatticeControllerIAMPolicy --policy-document file://recommended-inline-policy.json
aws eks create-pod-identity-association --cluster-name $CLUSTER_NAME --role-arn arn:aws:iam::$ACCOUNT_ID:role/VPCLatticeControllerIAMRole --namespace aws-application-networking-system --service-account gateway-api-controller
```

## Step 2 - Install the AWS Gateway API Controller

```shell
helm install gateway-api-controller \
  oci://public.ecr.aws/aws-application-networking-k8s/aws-gateway-controller-chart \
  --version v2.3.0 \
  --namespace aws-application-networking-system \
  --set serviceAccount.create=false \
  --set awsRegion=$AWS_REGION \
  --set clusterVpcId=$VPC_ID \
  --set awsAccountId=$ACCOUNT_ID \
  --set clusterName=$CLUSTER_NAME \
  --set defaultServiceNetwork=$SERVICE_NETWORK \
  --wait
```

`defaultServiceNetwork` creates a VPC Lattice service network with that name and associates it with the VPC of the cluster.

__Note:__ If Helm fails with `403 Forbidden`, an old login for `public.ecr.aws` may be saved on your machine. Run `helm registry logout public.ecr.aws` and try again.

Create the GatewayClass:

```shell
kubectl apply -f https://raw.githubusercontent.com/aws/aws-application-networking-k8s/v2.3.0/files/controller-installation/gatewayclass.yaml
```

## Step 3 - Create a Gateway resource

```yaml title="gateway.yml"
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: lattice-gateway # must match the VPC Lattice service network name
spec:
  gatewayClassName: amazon-vpc-lattice
  listeners:
    - protocol: HTTP
      name: http
      port: 80
```

Apply the file with `kubectl`:

```shell
cd examples/aws-gateway-api-controller-lattice
kubectl apply -f gateway.yml
kubectl get gateway lattice-gateway
```

Make sure the `PROGRAMMED` column shows `True`. The `ADDRESS` column stays empty until the Gateway has a route.

## Step 4 - Install Argo Rollouts and the plugin

```shell
kubectl create namespace argo-rollouts
kubectl apply --server-side -n argo-rollouts -f https://github.com/argoproj/argo-rollouts/releases/download/v1.11.0/install.yaml
```

Load the plugin. If your nodes are ARM, change `amd64` to `arm64` first:

```yaml title="argo-rollouts-config.yml"
apiVersion: v1
kind: ConfigMap
metadata:
  name: argo-rollouts-config # must be named like this
  namespace: argo-rollouts # must be in this namespace
data:
  trafficRouterPlugins: |-
    - name: "argoproj-labs/gatewayAPI"
      location: "https://github.com/argoproj-labs/rollouts-plugin-trafficrouter-gatewayapi/releases/download/v0.18.0/gatewayapi-plugin-linux-amd64"
```

Allow the plugin to edit HTTPRoutes. It needs nothing else for this guide:

```yaml title="cluster-role.yml"
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: argo-rollouts-gateway-api-plugin
rules:
  - apiGroups: ["gateway.networking.k8s.io"]
    resources: ["httproutes"]
    verbs: ["get", "list", "update", "patch"]
```

```yaml title="cluster-role-binding.yml"
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: argo-rollouts-gateway-api-plugin
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: argo-rollouts-gateway-api-plugin
subjects:
  - namespace: argo-rollouts
    kind: ServiceAccount
    name: argo-rollouts
```

Apply the files and restart Argo Rollouts, because it loads plugins only when it starts:

```shell
kubectl apply --server-side --force-conflicts -f argo-rollouts-config.yml
kubectl apply -f cluster-role.yml
kubectl apply -f cluster-role-binding.yml
kubectl rollout restart deployment -n argo-rollouts argo-rollouts
kubectl rollout status deployment -n argo-rollouts argo-rollouts
```

## Step 5 - Create HTTPRoute that defines a traffic split between two services

```yaml title="httproute.yml"
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: argo-rollouts-http-route
spec:
  parentRefs:
    - name: lattice-gateway
      sectionName: http
  rules:
    - backendRefs:
        - name: argo-rollouts-stable-service
          port: 80
        - name: argo-rollouts-canary-service
          port: 80
```

- Stable service

```yaml title="stable.yml"
apiVersion: v1
kind: Service
metadata:
  name: argo-rollouts-stable-service
spec:
  ports:
    - port: 80
      targetPort: http
      protocol: TCP
      name: http
  selector:
    app: rollouts-demo
```

- Canary service

```yaml title="canary.yml"
apiVersion: v1
kind: Service
metadata:
  name: argo-rollouts-canary-service
spec:
  ports:
    - port: 80
      targetPort: http
      protocol: TCP
      name: http
  selector:
    app: rollouts-demo
```

Apply the files with `kubectl`:

```shell
kubectl apply -f stable.yml
kubectl apply -f canary.yml
kubectl apply -f httproute.yml
```

## Step 6 - Create an example Rollout

```yaml title="rollout.yml"
apiVersion: argoproj.io/v1alpha1
kind: Rollout
metadata:
  name: rollouts-demo
spec:
  replicas: 2
  strategy:
    canary:
      canaryService: argo-rollouts-canary-service # our created canary service
      stableService: argo-rollouts-stable-service # our created stable service
      trafficRouting:
        plugins:
          argoproj-labs/gatewayAPI:
            httpRoute: argo-rollouts-http-route # our created httproute
            namespace: default # namespace where this rollout resides
      steps:
        - setWeight: 20
        - pause: {}
        - setWeight: 50
        - pause: {}
  revisionHistoryLimit: 2
  selector:
    matchLabels:
      app: rollouts-demo
  template:
    metadata:
      labels:
        app: rollouts-demo
    spec:
      containers:
        - name: rollouts-demo
          image: argoproj/rollouts-demo:blue
          ports:
            - name: http
              containerPort: 8080
              protocol: TCP
          readinessProbe:
            httpGet:
              path: /color
              port: http
          resources:
            requests:
              memory: 32Mi
              cpu: 5m
```

Apply the file with `kubectl` and check the status:

```shell
kubectl apply -f rollout.yml
kubectl argo rollouts get rollout rollouts-demo
```

VPC Lattice gives the route a DNS name that works only inside associated VPCs. It can take a minute or two to appear:

```shell
export LATTICE_HOST=$(kubectl get httproute argo-rollouts-http-route -o json | jq -r '.metadata.annotations["application-networking.k8s.aws/lattice-assigned-domain-name"]')
echo $LATTICE_HOST
```

Start a pod in the cluster to send requests from:

```shell
kubectl run client --image=curlimages/curl --restart=Never --command -- sleep infinity
kubectl wait --for=condition=Ready pod/client
kubectl exec client -- curl -s http://$LATTICE_HOST/color
```

Every request should return `"blue"`. If the first ones fail, wait a minute and try again: the DNS name can appear before
VPC Lattice is ready to serve it.

## Step 7 - Test the canary

Change the Rollout to use a different color for the `argoproj/rollouts-demo` image:

```shell
kubectl argo rollouts set image rollouts-demo rollouts-demo=argoproj/rollouts-demo:yellow
```

At the first pause (`setWeight: 20`), check the weights that the plugin writes into the HTTPRoute:

```shell
kubectl get httproute argo-rollouts-http-route -o jsonpath='{range .spec.rules[0].backendRefs[*]}{.name}={.weight}{"\n"}{end}'
```

```
argo-rollouts-stable-service=80
argo-rollouts-canary-service=20
```

Give VPC Lattice about a minute to apply them, then sample the traffic:

```shell
kubectl exec client -- sh -c "for i in \$(seq 1 1000); do curl -s http://$LATTICE_HOST/color; echo; done" | sort | uniq -c
```

```
    797 "blue"
    203 "yellow"
```

The exact counts vary a little between runs. Promote twice to finish the canary, once for each `pause: {}`:

```shell
kubectl argo rollouts promote rollouts-demo
```

## Header-based routing

[Header-based routing](../../docs/features/header-based-routing.md) works with two extra conditions.

**Set rule priorities.** The plugin adds its header rule after your own rules. VPC Lattice checks rules in priority
order, lowest number first, and by default the controller numbers them in the order they appear. Your catch-all rule
would win and the header would do nothing. Put the header rule first with these annotations on the HTTPRoute:

```yaml
metadata:
  name: argo-rollouts-http-route
  annotations:
    application-networking.k8s.aws/rule-0-priority: "50" # the rule in httproute.yml
    application-networking.k8s.aws/rule-1-priority: "10" # the header rule added by the plugin
```

If your route has more rules, give every rule a unique number and keep the header rule lowest.

**Use `exact` matches.** The controller does not support the regular expression matches that the plugin creates for `prefix`.

## Limitations

* **Weights above 999 are rejected.** If you set [`maxTrafficWeight`](../../docs/features/advanced-deployments.md), use 999 or less. With 1000, VPC Lattice
  refuses the update whenever one side gets all the traffic, and keeps the previous split.
* **The Rollout does not see these failures.** It can report `Healthy` while VPC Lattice still has the old rule, and the
  HTTPRoute still shows `Accepted`. Look for `FailedDeployModel` and `FailedBuildModel` events instead:

```shell
kubectl get events --field-selector type=Warning
```

## Clean up

Delete the HTTPRoute and the Gateway while the controller is still running, so that it can delete the VPC Lattice service and target groups:

```shell
kubectl delete rollout rollouts-demo
kubectl delete pod client
kubectl delete -f httproute.yml
kubectl delete -f stable.yml -f canary.yml
kubectl delete -f gateway.yml
```

The controller deletes unused target groups in the background. Before you go on, repeat this command until it prints nothing:

```shell
aws vpc-lattice list-target-groups --vpc-identifier $VPC_ID --query 'items[].name' --output text
```

Then remove the service network, which the controller does not delete. Start with its association to the VPC:

```shell
export ASSOCIATION_ID=$(aws vpc-lattice list-service-network-vpc-associations --vpc-identifier $VPC_ID --query "items[?serviceNetworkName=='$SERVICE_NETWORK'].id" --output text)
aws vpc-lattice delete-service-network-vpc-association --service-network-vpc-association-identifier $ASSOCIATION_ID
```

Repeat this command until it prints nothing, which takes about a minute:

```shell
aws vpc-lattice list-service-network-vpc-associations --vpc-identifier $VPC_ID --query 'items[].status' --output text
```

Then delete the service network itself:

```shell
export SERVICE_NETWORK_ID=$(aws vpc-lattice list-service-networks --query "items[?name=='$SERVICE_NETWORK'].id" --output text)
aws vpc-lattice delete-service-network --service-network-identifier $SERVICE_NETWORK_ID
```

Finally, remove the controller, its IAM role and the security group rule:

```shell
helm uninstall gateway-api-controller -n aws-application-networking-system
aws eks delete-pod-identity-association --cluster-name $CLUSTER_NAME --association-id $(aws eks list-pod-identity-associations --cluster-name $CLUSTER_NAME --namespace aws-application-networking-system --query 'associations[0].associationId' --output text)
aws iam delete-role-policy --role-name VPCLatticeControllerIAMRole --policy-name VPCLatticeControllerIAMPolicy
aws iam delete-role --role-name VPCLatticeControllerIAMRole
aws ec2 revoke-security-group-ingress --group-id $CLUSTER_SG --ip-permissions "PrefixListIds=[{PrefixListId=$PREFIX_LIST_ID}],IpProtocol=-1"
```
