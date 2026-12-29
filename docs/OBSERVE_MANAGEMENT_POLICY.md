# Observe Management Policy

Set `spec.managementPolicies` to `["Observe"]` to discover and report an existing
bucket without creating, updating, or deleting it.

```yaml
apiVersion: provider-ceph.ceph.crossplane.io/v1alpha1
kind: Bucket
metadata:
  name: existing-bucket
spec:
  managementPolicies:
  - Observe
  forProvider: {}
```

The provider checks `spec.providers` when set, or every configured backend when
it is not set. Backend labels with a value other than `"true"` exclude that
backend.

The observed state is reported in `status.atProvider.backends`. The overall
`Ready` condition is available when at least one configured backend contains the
bucket, matching the provider's `minReplicas` setting. A bucket missing from all
backends has no external resource and is not created. Backend API errors are
reported as reconciliation errors and as unavailable backend status.

Observed subresource drift is reported as unavailable subresource status. The
provider does not correct the drift. Deleting the `Bucket` custom resource does
not delete the external bucket.
