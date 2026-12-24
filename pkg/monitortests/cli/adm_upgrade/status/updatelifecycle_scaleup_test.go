package admupgradestatus

import (
	"strings"
	"testing"
	"time"
)

// lifecycle06postUpdateWorkerScaleUp models the post-update worker scale-up
// reported in OCPBUGS-161063: the control plane section still reports the
// completed update, while the worker pool has grown from 3 to 4 nodes and the
// new node is still joining. It is derived from lifecycle04controlPlaneUpdated
// by changing only the worker pool row (Completed 100% (3/3) ->
// Progressing 75% (3/4)) and adding one worker node row.
//
// This fixture is synthetic. It has not been byte-validated against a real
// Prow adm-upgrade-status artifact; worker rows are opaque non-empty strings
// to the parser, so the node assessment/phase text does not affect the
// lifecycle result.
var lifecycle06postUpdateWorkerScaleUp = `Unable to fetch alerts, ignoring alerts in 'Update Health':  failed to get alerts from Thanos: no token is currently in use for this session
= Control Plane =
Update to 4.20.0-0.ci-2025-08-13-121604-test-ci-op-njttt0ww-latest successfully completed at 2025-08-13T14:15:18Z (duration: 1h2m)

All control plane nodes successfully updated to 4.20.0-0.ci-2025-08-13-121604-test-ci-op-njttt0ww-latest

= Worker Upgrade =

WORKER POOL   ASSESSMENT   COMPLETION   STATUS
worker        Progressing  75% (3/4)    3 Available, 1 Progressing, 0 Draining

Worker Pool Nodes: worker
NAME                                         ASSESSMENT   PHASE     VERSION                                                    EST   MESSAGE
ip-10-0-0-72.us-west-1.compute.internal      Completed    Updated   4.20.0-0.ci-2025-08-13-121604-test-ci-op-njttt0ww-latest   -     
ip-10-0-100-255.us-west-1.compute.internal   Completed    Updated   4.20.0-0.ci-2025-08-13-121604-test-ci-op-njttt0ww-latest   -     
ip-10-0-106-212.us-west-1.compute.internal   Completed    Updated   4.20.0-0.ci-2025-08-13-121604-test-ci-op-njttt0ww-latest   -     
cloned-tc-76216-scaleup-abcde                Outdated     Pending   4.20.0-0.ci-2025-08-13-121604-test-ci-op-njttt0ww-latest   ?     

= Update Health =
SINCE     LEVEL   IMPACT   MESSAGE
1h1m36s   Info    None     Update is proceeding well`

func runWorkerScaleUpLifecycle(t *testing.T, snapshots []snapshot) (bool, string) {
	t.Helper()

	m := NewOcAdmUpgradeStatusChecker().(*monitor)
	m.ocAdmUpgradeStatus = append(m.ocAdmUpgradeStatus, snapshots...)

	layout := m.expectedLayout()
	if layout.FailureOutput != nil {
		t.Fatalf("synthetic fixture did not parse: %s", layout.FailureOutput.Output)
	}

	result := m.updateLifecycle(func() (int, error) { return 1, nil })
	if result.FailureOutput == nil {
		return false, ""
	}
	return true, result.FailureOutput.Output
}

// Regression: once the monitor has observed "The cluster is not updating.",
// a later sample that still has a fully updated control plane while a newly
// scaled-up worker is joining must be tolerated. At the unpatched baseline
// this fails with:
//
//	Unexpected observation 'control plane updated' in state 'after update'
func TestMonitor_UpdateLifecycle_PostUpdateWorkerScaleUp_Regression(t *testing.T) {
	t.Parallel()

	failed, output := runWorkerScaleUpLifecycle(t, []snapshot{
		{when: time.Now(), out: lifecycle01before},
		{when: time.Now(), out: lifecycle02updating},
		{when: time.Now(), out: lifecycle03controlPlaneNodesUpdated},
		{when: time.Now(), out: lifecycle04controlPlaneUpdated},
		{when: time.Now(), out: lifecycle05after},
		{when: time.Now(), out: lifecycle06postUpdateWorkerScaleUp},
	})
	if failed {
		t.Fatalf("expected post-update worker scale-up sample to be tolerated, got:\n%s", output)
	}
}

// Ordering control: the same scale-up sample before the first
// "The cluster is not updating." sample is already tolerated by the
// controlPlaneUpdated self-loop, so this passes at baseline too.
func TestMonitor_UpdateLifecycle_PostUpdateWorkerScaleUpBeforeNotUpdating_Regression(t *testing.T) {
	t.Parallel()

	failed, output := runWorkerScaleUpLifecycle(t, []snapshot{
		{when: time.Now(), out: lifecycle01before},
		{when: time.Now(), out: lifecycle02updating},
		{when: time.Now(), out: lifecycle03controlPlaneNodesUpdated},
		{when: time.Now(), out: lifecycle04controlPlaneUpdated},
		{when: time.Now(), out: lifecycle06postUpdateWorkerScaleUp},
		{when: time.Now(), out: lifecycle05after},
	})
	if failed {
		t.Fatalf("expected scale-up before 'not updating' to be tolerated, got:\n%s", output)
	}
}

// The tolerance must cover the whole joining window, not just the first
// sample that shows the increased worker count.
func TestMonitor_UpdateLifecycle_PostUpdateWorkerScaleUpSustainedWindow(t *testing.T) {
	t.Parallel()

	failed, output := runWorkerScaleUpLifecycle(t, []snapshot{
		{when: time.Now(), out: lifecycle01before},
		{when: time.Now(), out: lifecycle02updating},
		{when: time.Now(), out: lifecycle03controlPlaneNodesUpdated},
		{when: time.Now(), out: lifecycle04controlPlaneUpdated},
		{when: time.Now(), out: lifecycle05after},
		{when: time.Now(), out: lifecycle06postUpdateWorkerScaleUp},
		{when: time.Now(), out: lifecycle06postUpdateWorkerScaleUp},
	})
	if failed {
		t.Fatalf("expected repeated post-update worker scale-up samples to be tolerated, got:\n%s", output)
	}
}

// Negative/masking guard: the tolerance is narrow. A post-afterUpdate sample
// with a fully updated control plane but the same worker count as the
// pre-afterUpdate baseline must still fail, so same-count worker regressions
// are not hidden.
func TestMonitor_UpdateLifecycle_PostUpdateWorkerScaleUpSameCountStillFails(t *testing.T) {
	t.Parallel()

	failed, output := runWorkerScaleUpLifecycle(t, []snapshot{
		{when: time.Now(), out: lifecycle01before},
		{when: time.Now(), out: lifecycle02updating},
		{when: time.Now(), out: lifecycle03controlPlaneNodesUpdated},
		{when: time.Now(), out: lifecycle04controlPlaneUpdated},
		{when: time.Now(), out: lifecycle05after},
		{when: time.Now(), out: lifecycle04controlPlaneUpdated},
	})
	if !failed {
		t.Fatal("expected same-worker-count post-afterUpdate sample to fail")
	}
	const want = "Unexpected observation 'control plane updated' in state 'after update'"
	if !strings.Contains(output, want) {
		t.Fatalf("expected failure containing %q, got:\n%s", want, output)
	}
}
