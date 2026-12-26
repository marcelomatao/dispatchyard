package kuberunner

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
)

// markJob is the job that marks a signature as used: one that asks for no
// pod, so it is finished as soon as it is made, and that the cluster deletes
// once the mark no longer matters. A job, since a runner may make those and
// needs no other right for it.
func markJob(cfg *config, mark string) *batchv1.Job {
	none, ttl := int32(0), int32((2 * stepsign.MarkFor).Seconds())
	no := false
	labels := map[string]string{labelManaged: "dispatchyard"}
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "dy-used-" + mark, Labels: labels},
		Spec: batchv1.JobSpec{
			Completions: &none, Parallelism: &none, BackoffLimit: &none, TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: &no,
					Containers:                   []corev1.Container{{Name: "none", Image: cfg.image}},
				},
			},
		},
	}
}

// keepMark marks a signature as used in the steps' namespace, which every
// broker's runner shares, and refuses it when it is marked there already.
func (c *config) keepMark(ctx context.Context, mark string) error {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	_, err := c.client.BatchV1().Jobs(c.namespace).Create(ctx, markJob(c, mark), metav1.CreateOptions{})
	switch {
	case apierrors.IsAlreadyExists(err):
		return runner.ErrUsed
	case err != nil:
		return status.Errorf(codes.Unavailable, "kuberunner: mark the step's signature as used: %v", err)
	}
	return nil
}
