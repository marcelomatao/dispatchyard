package kuberunner

import (
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
)

// The labels a step's job and pod carry.
const (
	labelManaged = "app.kubernetes.io/managed-by"
	labelLease   = "dispatchyard.dev/lease"
	labelJob     = "batch.kubernetes.io/job-name"
	// container is the step's container in its pod.
	container = "step"
)

// jobName is the job of a lease: its id, which runner.CheckLease keeps to
// letters, digits and underscores, made a DNS label.
func jobName(lease string) string {
	return "dy-" + strings.ToLower(strings.ReplaceAll(lease, "_", "-"))
}

// jobFor is the job that runs r's step: once, on its lease's node, with
// the lease's memory and processor time as the pod's requests and its
// processor time as its limit too. The memory cap is the node agent's
// to hold, at memory.high, since a memory limit would kill the step.
// The pod gets no service account token, no service links, no extra
// privileges and the runtime's default seccomp profile.
func jobFor(cfg *config, r *runnerv1.RunRequest) *batchv1.Job {
	name := jobName(r.GetLeaseId())
	labels := map[string]string{labelManaged: "dispatchyard", labelLease: strings.ToLower(r.GetLeaseId())}
	res := corev1.ResourceRequirements{Requests: corev1.ResourceList{}, Limits: corev1.ResourceList{}}
	if m := r.GetCaps().GetMemoryHighBytes(); m > 0 {
		res.Requests[corev1.ResourceMemory] = *resource.NewQuantity(int64(min(m, 1<<62)), resource.BinarySI) //nolint:gosec // capped to fit
	}
	if c := r.GetCaps().GetCpuMillis(); c > 0 {
		q := *resource.NewMilliQuantity(int64(min(c, 1<<40)), resource.DecimalSI) //nolint:gosec // capped to fit
		res.Requests[corev1.ResourceCPU], res.Limits[corev1.ResourceCPU] = q, q
	}
	no := false
	none := int32(0)
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec: batchv1.JobSpec{
			BackoffLimit: &none,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					NodeSelector:                 map[string]string{corev1.LabelHostname: r.GetMachine()},
					AutomountServiceAccountToken: &no,
					EnableServiceLinks:           &no,
					Containers: []corev1.Container{{
						Name:      container,
						Image:     cfg.image,
						Command:   r.GetArgv(),
						Resources: res,
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: &no,
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
							SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
						},
						TerminationMessagePolicy: corev1.TerminationMessageReadFile,
					}},
					SecurityContext: &corev1.PodSecurityContext{SeccompProfile: &corev1.SeccompProfile{
						Type: corev1.SeccompProfileTypeRuntimeDefault}},
				},
			},
		},
	}
}
