package bucket

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	v1 "github.com/crossplane/crossplane-runtime/v2/apis/common/v1"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/go-logr/logr"
	"github.com/linode/provider-ceph/apis/provider-ceph/v1alpha1"
	apisv1alpha1 "github.com/linode/provider-ceph/apis/v1alpha1"
	"github.com/linode/provider-ceph/internal/backendstore"
	"github.com/linode/provider-ceph/internal/backendstore/backendstorefakes"
	"github.com/linode/provider-ceph/internal/consts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var (
	unexpectedItem resource.Managed
)

func TestObserveBasicErrors(t *testing.T) {
	t.Parallel()

	type fields struct {
		backendStore *backendstore.BackendStore
	}

	type args struct {
		mg resource.Managed
	}

	type want struct {
		err error
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"Invalid managed resource": {
			fields: fields{
				backendStore: backendstore.NewBackendStore(),
			},
			args: args{
				mg: unexpectedItem,
			},
			want: want{
				err: errors.New(errNotBucket),
			},
		},
		"S3 backend reference does not exist": {
			fields: fields{
				backendStore: backendstore.NewBackendStore(),
			},
			args: args{
				mg: &v1alpha1.Bucket{
					Spec: v1alpha1.BucketSpec{
						ResourceSpec: v1.ResourceSpec{
							ProviderConfigReference: &v1.Reference{
								Name: consts.S3Backend1,
							},
						},
					},
				},
			},
			want: want{
				err: errors.New(errNoS3BackendsStored),
			},
		},
		"S3 backend not referenced and none exist": {
			fields: fields{
				backendStore: backendstore.NewBackendStore(),
			},
			args: args{
				mg: &v1alpha1.Bucket{},
			},
			want: want{
				err: errors.New(errNoS3BackendsStored),
			},
		},
		"S3 backend exists but is disabled for bucket": {
			fields: fields{
				backendStore: func() *backendstore.BackendStore {
					bs := backendstore.NewBackendStore()
					bs.AddOrUpdateBackend(consts.S3Backend1, nil, nil, apisv1alpha1.HealthStatusHealthy)

					return bs
				}(),
			},
			args: args{
				mg: &v1alpha1.Bucket{
					ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{v1alpha1.BackendLabelPrefix + consts.S3Backend1: consts.FalseStr},
					},
					Status: v1alpha1.BucketStatus{
						AtProvider: v1alpha1.BucketObservation{
							Backends: v1alpha1.Backends{
								consts.S3Backend1: &v1alpha1.BackendInfo{
									BucketCondition: v1.Available(),
								},
							},
						},
						ResourceStatus: v1.ResourceStatus{
							ConditionedStatus: v1.ConditionedStatus{
								Conditions: []v1.Condition{
									v1.Available(),
								},
							},
						},
					},
				},
			},
			want: want{
				err: errors.New(errAllS3BackendsDisabled),
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := external{backendStore: tc.fields.backendStore, log: logr.Discard()}
			_, err := e.Observe(context.Background(), tc.args.mg)
			require.EqualError(t, err, tc.want.err.Error(), "unexpected error")
		})
	}
}

//nolint:maintidx // Function requires numerous checks.
func TestObserve(t *testing.T) {
	t.Parallel()

	type fields struct {
		backendStore    *backendstore.BackendStore
		autoPauseBucket bool
	}

	type args struct {
		mg resource.Managed
	}

	type want struct {
		o   managed.ExternalObservation
		err error
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"Bucket status is not available": {
			fields: fields{
				backendStore: func() *backendstore.BackendStore {
					bs := backendstore.NewBackendStore()
					bs.AddOrUpdateBackend(consts.S3Backend1, nil, nil, apisv1alpha1.HealthStatusHealthy)

					return bs
				}(),
			},
			args: args{
				mg: &v1alpha1.Bucket{
					Spec: v1alpha1.BucketSpec{
						ResourceSpec: v1.ResourceSpec{
							ProviderConfigReference: &v1.Reference{
								Name: consts.S3Backend1,
							},
						},
					},
					Status: v1alpha1.BucketStatus{
						AtProvider: v1alpha1.BucketObservation{
							Backends: v1alpha1.Backends{
								consts.S3Backend1: &v1alpha1.BackendInfo{
									BucketCondition: v1.Available(),
								},
							},
						},
						ResourceStatus: v1.ResourceStatus{
							ConditionedStatus: v1.ConditionedStatus{
								Conditions: []v1.Condition{
									v1.Creating(),
								},
							},
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:   true,
					ResourceUpToDate: false,
				},
			},
		},
		"One of the backends is not ready": {
			fields: fields{
				backendStore: func() *backendstore.BackendStore {
					bs := backendstore.NewBackendStore()
					bs.AddOrUpdateBackend(consts.S3Backend1, nil, nil, apisv1alpha1.HealthStatusHealthy)

					return bs
				}(),
			},
			args: args{
				mg: &v1alpha1.Bucket{
					Spec: v1alpha1.BucketSpec{
						Providers: []string{consts.S3Backend1},
						ResourceSpec: v1.ResourceSpec{
							ProviderConfigReference: &v1.Reference{
								Name: consts.S3Backend1,
							},
						},
					},
					Status: v1alpha1.BucketStatus{
						AtProvider: v1alpha1.BucketObservation{
							Backends: v1alpha1.Backends{
								consts.S3Backend1: &v1alpha1.BackendInfo{
									BucketCondition: v1.Unavailable(),
								},
							},
						},
						ResourceStatus: v1.ResourceStatus{
							ConditionedStatus: v1.ConditionedStatus{
								Conditions: []v1.Condition{
									v1.Available(),
								},
							},
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:   true,
					ResourceUpToDate: false,
				},
			},
		},
		"Bucket check on external - error": {
			fields: fields{
				backendStore: func() *backendstore.BackendStore {
					fake := backendstorefakes.FakeS3Client{
						HeadBucketStub: func(ctx context.Context, hbi *s3.HeadBucketInput, f ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
							return nil, errors.New("some error")
						},
					}

					bs := backendstore.NewBackendStore()
					bs.AddOrUpdateBackend(consts.S3Backend1, &fake, nil, apisv1alpha1.HealthStatusHealthy)

					return bs
				}(),
			},
			args: args{
				mg: &v1alpha1.Bucket{
					ObjectMeta: metav1.ObjectMeta{
						Name: "bucket-check-external-error",
					},
					Spec: v1alpha1.BucketSpec{
						Providers: []string{consts.S3Backend1},
						ResourceSpec: v1.ResourceSpec{
							ProviderConfigReference: &v1.Reference{
								Name: consts.S3Backend1,
							},
						},
					},
					Status: v1alpha1.BucketStatus{
						AtProvider: v1alpha1.BucketObservation{
							Backends: v1alpha1.Backends{
								consts.S3Backend1: &v1alpha1.BackendInfo{
									BucketCondition: v1.Available(),
								},
							},
						},
						ResourceStatus: v1.ResourceStatus{
							ConditionedStatus: v1.ConditionedStatus{
								Conditions: []v1.Condition{
									v1.Available(),
								},
							},
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:    true,
					ResourceUpToDate:  true,
					ConnectionDetails: managed.ConnectionDetails{},
				},
			},
		},
		"Bucket check on external - not exists": {
			fields: fields{
				backendStore: func() *backendstore.BackendStore {
					fake := backendstorefakes.FakeS3Client{
						HeadBucketStub: func(ctx context.Context, hbi *s3.HeadBucketInput, f ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
							return nil, &s3types.NotFound{}
						},
					}

					bs := backendstore.NewBackendStore()
					bs.AddOrUpdateBackend(consts.S3Backend1, &fake, nil, apisv1alpha1.HealthStatusHealthy)

					return bs
				}(),
			},
			args: args{
				mg: &v1alpha1.Bucket{
					ObjectMeta: metav1.ObjectMeta{
						Name: "bucket-check-external-not-exists",
					},
					Spec: v1alpha1.BucketSpec{
						Providers: []string{consts.S3Backend1},
						ResourceSpec: v1.ResourceSpec{
							ProviderConfigReference: &v1.Reference{
								Name: consts.S3Backend1,
							},
						},
					},
					Status: v1alpha1.BucketStatus{
						AtProvider: v1alpha1.BucketObservation{
							Backends: v1alpha1.Backends{
								consts.S3Backend1: &v1alpha1.BackendInfo{
									BucketCondition: v1.Available(),
								},
							},
						},
						ResourceStatus: v1.ResourceStatus{
							ConditionedStatus: v1.ConditionedStatus{
								Conditions: []v1.Condition{
									v1.Available(),
								},
							},
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:    true,
					ResourceUpToDate:  false,
					ConnectionDetails: managed.ConnectionDetails{},
				},
			},
		},
		"Bucket check on external - ok": {
			fields: fields{
				backendStore: func() *backendstore.BackendStore {
					fake := backendstorefakes.FakeS3Client{
						HeadBucketStub: func(ctx context.Context, hbi *s3.HeadBucketInput, f ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
							return &s3.HeadBucketOutput{}, nil
						},
					}

					bs := backendstore.NewBackendStore()
					bs.AddOrUpdateBackend(consts.S3Backend1, &fake, nil, apisv1alpha1.HealthStatusHealthy)

					return bs
				}(),
			},
			args: args{
				mg: &v1alpha1.Bucket{
					ObjectMeta: metav1.ObjectMeta{
						Name: "bucket-check-external-ok",
					},
					Spec: v1alpha1.BucketSpec{
						Providers: []string{consts.S3Backend1},
						ResourceSpec: v1.ResourceSpec{
							ProviderConfigReference: &v1.Reference{
								Name: consts.S3Backend1,
							},
						},
					},
					Status: v1alpha1.BucketStatus{
						AtProvider: v1alpha1.BucketObservation{
							Backends: v1alpha1.Backends{
								consts.S3Backend1: &v1alpha1.BackendInfo{
									BucketCondition: v1.Available(),
								},
							},
						},
						ResourceStatus: v1.ResourceStatus{
							ConditionedStatus: v1.ConditionedStatus{
								Conditions: []v1.Condition{
									v1.Available(),
								},
							},
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:    true,
					ResourceUpToDate:  true,
					ConnectionDetails: managed.ConnectionDetails{},
				},
			},
		},
		"Bucket check on external - Auto pause bucket is not paused": {
			fields: fields{
				backendStore: func() *backendstore.BackendStore {
					fake := backendstorefakes.FakeS3Client{
						HeadBucketStub: func(ctx context.Context, hbi *s3.HeadBucketInput, f ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
							return &s3.HeadBucketOutput{}, nil
						},
					}

					bs := backendstore.NewBackendStore()
					bs.AddOrUpdateBackend(consts.S3Backend1, &fake, nil, apisv1alpha1.HealthStatusHealthy)

					return bs
				}(),
				autoPauseBucket: true,
			},
			args: args{
				mg: &v1alpha1.Bucket{
					Spec: v1alpha1.BucketSpec{
						Providers: []string{consts.S3Backend1},
						ResourceSpec: v1.ResourceSpec{
							ProviderConfigReference: &v1.Reference{
								Name: consts.S3Backend1,
							},
						},
					},
					Status: v1alpha1.BucketStatus{
						AtProvider: v1alpha1.BucketObservation{
							Backends: v1alpha1.Backends{
								consts.S3Backend1: &v1alpha1.BackendInfo{
									BucketCondition: v1.Available(),
								},
							},
						},
						ResourceStatus: v1.ResourceStatus{
							ConditionedStatus: v1.ConditionedStatus{
								Conditions: []v1.Condition{
									v1.Available(),
								},
							},
						},
					},
				},
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:   true,
					ResourceUpToDate: false,
				},
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := external{backendStore: tc.fields.backendStore, autoPauseBucket: tc.fields.autoPauseBucket, log: logr.Discard()}
			got, err := e.Observe(context.Background(), tc.args.mg)
			require.ErrorIs(t, err, tc.want.err, "unexpected error")
			assert.Equal(t, got, tc.want.o, "unexpected result")
		})
	}
}

func TestObserveOnlyDiscoversBucketState(t *testing.T) {
	t.Parallel()

	t.Run("existing bucket on one of two backends", func(t *testing.T) {
		t.Parallel()

		existing := &backendstorefakes.FakeS3Client{
			HeadBucketStub: func(context.Context, *s3.HeadBucketInput, ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
				return &s3.HeadBucketOutput{}, nil
			},
		}
		missing := &backendstorefakes.FakeS3Client{
			HeadBucketStub: func(context.Context, *s3.HeadBucketInput, ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
				return nil, &s3types.NotFound{}
			},
		}
		bs := backendstore.NewBackendStore()
		bs.AddOrUpdateBackend(consts.S3Backend1, existing, nil, apisv1alpha1.HealthStatusHealthy)
		bs.AddOrUpdateBackend(consts.S3Backend2, missing, nil, apisv1alpha1.HealthStatusHealthy)

		bucket := &v1alpha1.Bucket{
			ObjectMeta: metav1.ObjectMeta{Name: "observe-existing"},
			Spec: v1alpha1.BucketSpec{
				Providers: []string{consts.S3Backend1, consts.S3Backend2},
				ResourceSpec: v1.ResourceSpec{
					ManagementPolicies: v1.ManagementPolicies{v1.ManagementActionObserve},
				},
			},
		}

		e := external{backendStore: bs, minReplicas: 1, log: logr.Discard()}
		got, err := e.Observe(context.Background(), bucket)
		require.NoError(t, err)
		assert.True(t, got.ResourceExists)
		assert.True(t, got.ResourceUpToDate)
		assert.True(t, bucket.Status.AtProvider.Backends[consts.S3Backend1].BucketCondition.Equal(v1.Available()))
		assert.Equal(t, v1.Unavailable().Reason, bucket.Status.AtProvider.Backends[consts.S3Backend2].BucketCondition.Reason)
		assert.True(t, bucket.Status.GetCondition(v1.TypeReady).Equal(v1.Available()))
	})

	t.Run("bucket missing on all backends", func(t *testing.T) {
		t.Parallel()

		fake := &backendstorefakes.FakeS3Client{
			HeadBucketStub: func(context.Context, *s3.HeadBucketInput, ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
				return nil, &s3types.NotFound{}
			},
		}
		bs := backendstore.NewBackendStore()
		bs.AddOrUpdateBackend(consts.S3Backend1, fake, nil, apisv1alpha1.HealthStatusHealthy)

		bucket := &v1alpha1.Bucket{
			ObjectMeta: metav1.ObjectMeta{Name: "observe-missing"},
			Spec: v1alpha1.BucketSpec{
				ResourceSpec: v1.ResourceSpec{ManagementPolicies: v1.ManagementPolicies{v1.ManagementActionObserve}},
			},
		}

		e := external{backendStore: bs, minReplicas: 1, log: logr.Discard()}
		got, err := e.Observe(context.Background(), bucket)
		require.NoError(t, err)
		assert.False(t, got.ResourceExists)
		assert.False(t, got.ResourceUpToDate)
		assert.True(t, bucket.Status.GetCondition(v1.TypeReady).Equal(v1.Unavailable()))
	})

	t.Run("backend error is returned", func(t *testing.T) {
		t.Parallel()

		fake := &backendstorefakes.FakeS3Client{
			HeadBucketStub: func(context.Context, *s3.HeadBucketInput, ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
				return nil, errors.New("backend unavailable")
			},
		}
		bs := backendstore.NewBackendStore()
		bs.AddOrUpdateBackend(consts.S3Backend1, fake, nil, apisv1alpha1.HealthStatusHealthy)

		bucket := &v1alpha1.Bucket{
			ObjectMeta: metav1.ObjectMeta{Name: "observe-error"},
			Spec: v1alpha1.BucketSpec{
				ResourceSpec: v1.ResourceSpec{ManagementPolicies: v1.ManagementPolicies{v1.ManagementActionObserve}},
			},
		}

		e := external{backendStore: bs, minReplicas: 1, log: logr.Discard()}
		got, err := e.Observe(context.Background(), bucket)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "backend unavailable")
		assert.False(t, got.ResourceExists)
		assert.True(t, bucket.Status.GetCondition(v1.TypeReady).Equal(v1.Unavailable()))
	})
}

// TestObserveDisabledBucketNoBackendsDoesNotTriggerCreate proves the fix for an etcd write loop.
//
// Root cause: a disabled bucket with empty backends caused Observe to return ResourceExists:false,
// which triggered the Crossplane reconciler to call Create on every cycle — 3 etcd writes per
// reconcile × thousands of buckets. The fix returns ResourceExists:true so Create is never invoked.
func TestObserveDisabledBucketNoBackendsDoesNotTriggerCreate(t *testing.T) {
	t.Parallel()

	scheme := runtime.NewScheme()
	scheme.AddKnownTypes(v1alpha1.SchemeGroupVersion, &v1alpha1.Bucket{}, &v1alpha1.BucketList{})

	bs := backendstore.NewBackendStore()
	bs.AddOrUpdateBackend("s3-backend-1", nil, nil, apisv1alpha1.HealthStatusHealthy)

	t.Run("disabled bucket with no backends returns ResourceExists:true preventing Create", func(t *testing.T) {
		t.Parallel()

		// Exact state that caused the loop: disabled=true, backends={}, condition not yet Unavailable.
		bucket := &v1alpha1.Bucket{
			ObjectMeta: metav1.ObjectMeta{Name: "disabled-no-backends"},
			Spec:       v1alpha1.BucketSpec{Disabled: true},
			Status: v1alpha1.BucketStatus{
				ResourceStatus: v1.ResourceStatus{
					ConditionedStatus: v1.ConditionedStatus{
						Conditions: []v1.Condition{v1.Creating()},
					},
				},
			},
		}

		cl := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(bucket).
			WithStatusSubresource(bucket).
			Build()

		e := external{kubeClient: cl, kubeReader: cl, backendStore: bs, log: logr.Discard()}

		obs, err := e.Observe(context.Background(), bucket)
		require.NoError(t, err)
		// ResourceExists:true is the gate that stops the loop — the Crossplane reconciler only
		// invokes Create (and its three annotation writes) when ResourceExists:false.
		assert.True(t, obs.ResourceExists, "must be true to prevent Create being called")
		assert.True(t, obs.ResourceUpToDate)
	})

	t.Run("non-disabled bucket with no backends still returns ResourceExists:false", func(t *testing.T) {
		t.Parallel()

		bucket := &v1alpha1.Bucket{
			ObjectMeta: metav1.ObjectMeta{Name: "enabled-no-backends"},
		}

		cl := fake.NewClientBuilder().
			WithScheme(scheme).
			WithObjects(bucket).
			WithStatusSubresource(bucket).
			Build()

		e := external{kubeClient: cl, kubeReader: cl, backendStore: bs, log: logr.Discard()}

		obs, err := e.Observe(context.Background(), bucket)
		require.NoError(t, err)
		assert.False(t, obs.ResourceExists, "active bucket with no backends must still trigger Create")
	})
}
