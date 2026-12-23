package kuberunner

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
)

// A step's job runs it once, on its lease's node, with its caps as the
// pod's requests, its processor time as a limit and no memory limit, no
// service account token and no extra privileges.
func TestJobForRunsTheStepOnceOnItsNode(t *testing.T) {
	j := jobFor(&config{namespace: "steps", image: testImage}, &runnerv1.RunRequest{LeaseId: "lse_A1",
		Machine: "builder-1", Argv: []string{"make", "check"}, Caps: &runnerv1.Caps{MemoryHighBytes: 64 << 20, CpuMillis: 500}})
	if j.Name != "dy-lse-a1" {
		t.Errorf("the job's name: %s", j.Name)
	}
	spec := j.Spec.Template.Spec
	c := spec.Containers[0]
	if *j.Spec.BackoffLimit != 0 || spec.RestartPolicy != corev1.RestartPolicyNever ||
		spec.NodeSelector[corev1.LabelHostname] != "builder-1" || *spec.AutomountServiceAccountToken ||
		c.Image != testImage || strings.Join(c.Command, " ") != "make check" || len(c.Args) != 0 {
		t.Errorf("the job: %+v", j.Spec)
	}
	if c.Resources.Requests.Memory().Value() != 64<<20 || c.Resources.Requests.Cpu().MilliValue() != 500 ||
		c.Resources.Limits.Cpu().MilliValue() != 500 || !c.Resources.Limits.Memory().IsZero() {
		t.Errorf("the step's resources: %+v; want its caps as requests, a processor limit and no memory limit", c.Resources)
	}
	if *c.SecurityContext.AllowPrivilegeEscalation || len(c.SecurityContext.Capabilities.Drop) != 1 {
		t.Errorf("the step's security context: %+v", c.SecurityContext)
	}
	if j.Spec.Template.Labels[labelLease] != "lse_a1" {
		t.Errorf("the pod's labels: %v", j.Spec.Template.Labels)
	}
	none := jobFor(&config{image: testImage}, &runnerv1.RunRequest{LeaseId: "l", Machine: "m", Argv: []string{"x"}})
	if r := none.Spec.Template.Spec.Containers[0].Resources; len(r.Requests) != 0 || len(r.Limits) != 0 {
		t.Errorf("a step with no caps asks for %+v", r)
	}
}
