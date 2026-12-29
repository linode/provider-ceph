package bucket

import (
	"context"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel"
	"golang.org/x/sync/errgroup"

	xpv1 "github.com/crossplane/crossplane-runtime/v2/apis/common/v1"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	"github.com/linode/provider-ceph/apis/provider-ceph/v1alpha1"
	"github.com/linode/provider-ceph/internal/consts"
	"github.com/linode/provider-ceph/internal/otel/traces"
	"github.com/linode/provider-ceph/internal/rgw"
)

func isObserveOnly(bucket *v1alpha1.Bucket) bool {
	policies := bucket.GetManagementPolicies()
	return len(policies) == 1 && policies[0] == xpv1.ManagementActionObserve
}

func setObservedSubresourceStatus(bucketName string, bucketBackends *bucketBackends, subResourceClient SubresourceClient, status ResourceStatus, backendNames []string) {
	for _, backendName := range backendNames {
		condition := xpv1.Available()
		if status == NeedsUpdate || status == NeedsDeletion {
			condition = xpv1.Unavailable().WithMessage("external subresource drift detected")
		}

		switch subResourceClient.(type) {
		case *LifecycleConfigurationClient:
			bucketBackends.setLifecycleConfigCondition(bucketName, backendName, &condition)
		case *VersioningConfigurationClient:
			bucketBackends.setVersioningConfigCondition(bucketName, backendName, &condition)
		case *ObjectLockConfigurationClient:
			bucketBackends.setObjectLockConfigCondition(bucketName, backendName, &condition)
		case *ServerSideEncryptionConfigurationClient:
			bucketBackends.setSSEConfigCondition(bucketName, backendName, &condition)
		case *CORSConfigurationClient:
			bucketBackends.setCORSConfigCondition(bucketName, backendName, &condition)
		}
	}
}

// observeOnly discovers the external bucket and its subresources without calling
// any create, update, or delete operation.
func (c *external) observeOnly(ctx context.Context, bucket *v1alpha1.Bucket, log logr.Logger) (managed.ExternalObservation, error) {
	providerNames := getBucketProvidersFilterDisabledLabel(bucket, c.backendStore.GetAllBackendNames())
	if len(providerNames) == 0 {
		err := errors.New(errAllS3BackendsDisabled)
		return managed.ExternalObservation{}, err
	}

	backendClients := c.backendStore.GetBackendS3Clients(providerNames)
	bucketBackends := newBucketBackends()
	resourceExists := false
	existingProviderNames := make([]string, 0, len(providerNames))
	var observeErr error

	if c.operationTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.operationTimeout)
		defer cancel()
	}

	for _, backendName := range providerNames {
		backendClient, ok := backendClients[backendName]
		if !ok {
			err := errors.New("backend S3 client is unavailable")
			bucketBackends.setBucketCondition(bucket.Name, backendName, xpv1.Unavailable().WithMessage(err.Error()))
			if observeErr == nil {
				observeErr = err
			}
			continue
		}

		exists, err := rgw.BucketExists(ctx, backendClient, bucket.Name)
		if err != nil {
			log.Info("Error observing bucket on backend", consts.KeyBucketName, bucket.Name, consts.KeyBackendName, backendName, "error", err.Error())
			bucketBackends.setBucketCondition(bucket.Name, backendName, xpv1.Unavailable().WithMessage(err.Error()))
			if observeErr == nil {
				observeErr = err
			}
			continue
		}
		if exists {
			resourceExists = true
			existingProviderNames = append(existingProviderNames, backendName)
			bucketBackends.setBucketCondition(bucket.Name, backendName, xpv1.Available())
		} else {
			bucketBackends.setBucketCondition(bucket.Name, backendName, xpv1.Unavailable().WithMessage("bucket does not exist"))
		}
	}

	resourceUpToDate := resourceExists
	if resourceExists {
		for _, subResourceClient := range c.subresourceClients {
			status, err := subResourceClient.Observe(ctx, bucket, existingProviderNames)
			if err != nil {
				if observeErr == nil {
					observeErr = errors.Wrap(err, errObserveSubresource)
				}
				resourceUpToDate = false
				continue
			}
			if status == NeedsUpdate || status == NeedsDeletion {
				resourceUpToDate = false
			}
			setObservedSubresourceStatus(bucket.Name, bucketBackends, subResourceClient, status, existingProviderNames)
		}
	}

	if c.kubeClient != nil {
		err := c.updateBucketCR(ctx, bucket, func(bucketLatest *v1alpha1.Bucket) UpdateRequired {
			preUpdateStatus := bucketLatest.Status.DeepCopy()
			setBucketStatus(bucketLatest, bucketBackends, providerNames, c.minReplicas)
			if bucketStatusConditionsEqual(*preUpdateStatus, bucketLatest.Status) {
				return NoUpdateRequired
			}
			return NeedsStatusUpdate
		})
		if err != nil {
			return managed.ExternalObservation{}, err
		}
	} else {
		setBucketStatus(bucket, bucketBackends, providerNames, c.minReplicas)
	}

	if observeErr != nil {
		return managed.ExternalObservation{
			ResourceExists:    resourceExists,
			ResourceUpToDate:  resourceUpToDate,
			ConnectionDetails: managed.ConnectionDetails{},
		}, observeErr
	}

	return managed.ExternalObservation{
		ResourceExists:    resourceExists,
		ResourceUpToDate:  resourceUpToDate,
		ConnectionDetails: managed.ConnectionDetails{},
	}, nil
}

//nolint:gocyclo,cyclop // Function requires numerous checks.
func (c *external) Observe(ctx context.Context, mg resource.Managed) (managed.ExternalObservation, error) {
	ctx, span := otel.Tracer("").Start(ctx, "bucket.external.Observe")
	defer span.End()
	ctx, log := traces.InjectTraceAndLogger(ctx, c.log)

	bucket, ok := mg.(*v1alpha1.Bucket)
	if !ok {
		err := errors.New(errNotBucket)
		traces.SetAndRecordError(span, err)

		return managed.ExternalObservation{}, err
	}

	if !c.backendStore.BackendsAreStored() {
		err := errors.New(errNoS3BackendsStored)
		traces.SetAndRecordError(span, err)

		return managed.ExternalObservation{}, err
	}

	if isObserveOnly(bucket) {
		return c.observeOnly(ctx, bucket, log)
	}

	if len(bucket.Status.AtProvider.Backends) == 0 {
		if bucket.Spec.Disabled && bucket.GetDeletionTimestamp() == nil {
			// This is an edge case:
			// 1. The Bucket CR has no corresponding S3 bucket on any backends.
			// 2. The Bucket CR is disabled.
			// 3. The Bucket CR has NOT been deleted.
			//
			// Therefore we can assume its S3 buckets were never created on any backends or they
			// were successfully removed when the CR was disabled. Either way, there is nothing
			// for provider-ceph to do, so we return true/true for the external observation.
			//
			// This may seem counterintuitive given that the external resource does not exist.
			// However, were we to return "ResourceExists: false" in this scenario, the crossplane
			// runtime would update the "external-create-pending" annotation on the CR and call
			// provider ceph's Create() method which will just return early as the CR is disabled.
			// This results in an infinite loop of crossplane-runtime re-queuing the disabled CR
			// and updating the same annotation repeatedly even though it is already in the desired
			// state for a disabled CR. Over time these annotation writes will fill up the ETCD DB.
			return managed.ExternalObservation{
				ResourceExists:   true,
				ResourceUpToDate: true,
			}, nil
		}

		return managed.ExternalObservation{
			ResourceExists:   false,
			ResourceUpToDate: true,
		}, nil
	}

	if (bucket.Spec.AutoPause || c.autoPauseBucket) && !isBucketPaused(bucket) {
		return managed.ExternalObservation{
			ResourceExists:   true,
			ResourceUpToDate: false,
		}, nil
	}

	if !bucket.Status.GetCondition(xpv1.TypeReady).Equal(xpv1.Available()) {
		return managed.ExternalObservation{
			ResourceExists:   true,
			ResourceUpToDate: false,
		}, nil
	}

	providerNames := getBucketProvidersFilterDisabledLabel(bucket, c.backendStore.GetAllBackendNames())
	if len(providerNames) == 0 {
		err := errors.New(errAllS3BackendsDisabled)
		traces.SetAndRecordError(span, err)

		return managed.ExternalObservation{}, err
	}
	backendClients := c.backendStore.GetBackendS3Clients(providerNames)

	// Check that the Bucket CR is Available according to its Status backends.
	if !isBucketAvailableFromStatus(bucket, providerNames, backendClients) {
		return managed.ExternalObservation{
			ResourceExists:   true,
			ResourceUpToDate: false,
		}, nil
	}

	// Observe sub-resources for the Bucket to check if they too are up to date.
	for _, subResourceClient := range c.subresourceClients {
		obs, err := subResourceClient.Observe(ctx, bucket, providerNames)
		if err != nil {
			err := errors.Wrap(err, errObserveSubresource)
			traces.SetAndRecordError(span, err)

			return managed.ExternalObservation{}, err
		}
		if obs == NeedsUpdate || obs == NeedsDeletion {
			return managed.ExternalObservation{
				ResourceExists:   true,
				ResourceUpToDate: false,
			}, nil
		}
	}

	// Create a new context and cancel it when we have either found the bucket
	// somewhere or cannot find it anywhere.
	ctxC, cancel := context.WithTimeout(ctx, c.operationTimeout)
	defer cancel()

	g := new(errgroup.Group)

	// Check for the bucket on each backend in a separate go routine
	for beName, backendClient := range backendClients {
		g.Go(func() error {
			bucketExists, err := rgw.BucketExists(ctxC, backendClient, bucket.Name)
			if err != nil {
				traces.SetAndRecordError(span, err)

				log.Info("Error observing bucket on backend", consts.KeyBucketName, bucket.Name, consts.KeyBackendName, beName, "error", err.Error())

				// If we have a connectivity issue it doesn't make sense to reconcile the bucket immediately.
				return nil
			} else if !bucketExists {
				err := errors.New("bucket does not exist")
				log.Info("Bucket not found on backend during observation", consts.KeyBucketName, bucket.Name, consts.KeyBackendName, beName)
				traces.SetAndRecordError(span, err)

				return err
			}

			return nil
		})
	}

	// If the bucket is disabled, or if we have received an error finding the bucket on a backend,
	// then the Bucket can be considered NOT up to date.
	// A disabled bucket is considered not up to date so that Update can be performed next to
	// perform the necessary cleanup.
	resourceUpToDate := !bucket.Spec.Disabled
	if err := g.Wait(); err != nil {
		resourceUpToDate = false
	}

	return managed.ExternalObservation{
		// Return false when the external resource does not exist. This lets
		// the managed resource reconciler know that it needs to call Create to
		// (re)create the resource, or that it has successfully been deleted.
		ResourceExists: true,

		// Return false when the external resource exists, but it not up to date
		// with the desired managed resource state. This lets the managed
		// resource reconciler know that it needs to call Update.
		ResourceUpToDate: resourceUpToDate,

		// Return any details that may be required to connect to the external
		// resource. These will be stored as the connection secret.
		ConnectionDetails: managed.ConnectionDetails{},
	}, nil
}
