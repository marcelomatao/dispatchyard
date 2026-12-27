package kuberunner

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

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
	// labelJobUID names the one job, of all of a name, that made a pod.
	labelJobUID = "batch.kubernetes.io/controller-uid"
	// labelQueue names the local queue of Kueue that a job waits in.
	labelQueue = "kueue.x-k8s.io/queue-name"
	// container is the step's container in its pod.
	container = "step"
	// gateRun is the scheduling gate of a queued job's pods: the cluster starts
	// none of them until the runner takes it off.
	gateRun = "dispatchyard.dev/run"
)

// How long a queued job may go on, from when Kueue lets it start.
const (
	// queuedStart is that time until the runner lets its step begin. A job
	// whose runner is gone gives its room in the queue back after it.
	queuedStart = 10 * time.Minute
	// queuedRun is that time from then on.
	queuedRun = 7 * 24 * time.Hour
)

// stepUser is the user and group every step runs as: not root, so the
// namespace can enforce Pod Security's restricted level.
const stepUser = 65532

// jobName is the job of a lease: its id, which runner.CheckLease keeps to
// letters, digits and underscores, made a DNS label, and a hash of the id
// as it is, so ids that differ only in case or at an underscore get jobs
// of their own.
func jobName(lease string) string {
	sum := sha256.Sum256([]byte(lease))
	return "dy-" + strings.ToLower(strings.ReplaceAll(lease, "_", "-")) + "-" + hex.EncodeToString(sum[:4])
}

// jobFor is the job that runs r's step: once, on its lease's node, with
// the lease's memory and processor time as the pod's requests and its
// processor time as its limit too. The memory cap is the node agent's
// to hold, at memory.high, since a memory limit would kill the step.
// The pod gets no service account token, no service links, no extra
// privileges and the runtime's default seccomp profile, and runs as
// stepUser. A finished job is deleted by the cluster after ten minutes,
// should the runner not be there to delete it.
//
// A job for queue, a local queue of Kueue, names no node and is made
// suspended: Kueue lets it start once the queue has room, on the nodes that the
// queue's flavor says, and nothing else does, even where Kueue is not running.
// Its pods have the gate gateRun, which the runner takes off one of them, once,
// so its step runs once and only while a runner watches it. It has a memory
// limit too, since its node may have no agent of its lease's customer.
func jobFor(cfg *config, r *runnerv1.RunRequest, queue string) *batchv1.Job {
	name := jobName(r.GetLeaseId())
	labels := map[string]string{labelManaged: "dispatchyard", labelLease: name}
	res := corev1.ResourceRequirements{Requests: corev1.ResourceList{}, Limits: corev1.ResourceList{}}
	if m := r.GetCaps().GetMemoryHighBytes(); m > 0 {
		res.Requests[corev1.ResourceMemory] = *resource.NewQuantity(int64(min(m, 1<<62)), resource.BinarySI) //nolint:gosec // capped to fit
	}
	if c := r.GetCaps().GetCpuMillis(); c > 0 {
		q := *resource.NewMilliQuantity(int64(min(c, 1<<40)), resource.DecimalSI) //nolint:gosec // capped to fit
		res.Requests[corev1.ResourceCPU], res.Limits[corev1.ResourceCPU] = q, q
	}
	no, yes := false, true
	none, ttl := int32(0), int32(600)
	user := int64(stepUser)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &none,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					// By the node's own name, which the grants give; a
					// hostname label may differ from it.
					Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
						RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
							NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchFields: []corev1.NodeSelectorRequirement{{
								Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{r.GetMachine()},
							}}}},
						},
					}},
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
						},
						TerminationMessagePolicy: corev1.TerminationMessageReadFile,
					}},
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   &yes,
						RunAsUser:      &user,
						RunAsGroup:     &user,
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
				},
			},
		},
	}
	if queue != "" {
		job.Labels = map[string]string{labelManaged: "dispatchyard", labelLease: name, labelQueue: queue}
		job.Spec.Suspend, job.Spec.Template.Spec.Affinity = &yes, nil
		job.Spec.ActiveDeadlineSeconds = seconds(queuedStart)
		job.Spec.Template.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: gateRun}}
		if m, ok := res.Requests[corev1.ResourceMemory]; ok {
			res.Limits[corev1.ResourceMemory] = m
		}
	}
	return job
}

func seconds(d time.Duration) *int64 { s := int64(d / time.Second); return &s }
