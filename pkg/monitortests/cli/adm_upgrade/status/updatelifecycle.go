package admupgradestatus

import (
	"fmt"
	"strings"
	"time"

	"github.com/openshift/origin/pkg/test/ginkgo/junitapi"
)

// wasUpdatedFn returns how many times was the cluster updated while the test was running
type wasUpdatedFn func() (int, error)

// workerNodeCount returns the number of worker nodes listed in the worker
// section. The boolean is false when the output has no worker data, as is the
// case for "The cluster is not updating." and for clusters without a worker
// section (e.g. SNO).
//
// Summing the parsed node rows is preferred over parsing the pool completion
// totals (e.g. "75% (3/4)") because the rows are the parser's ground truth and
// have already been validated, while the totals are presentation text.
func workerNodeCount(workers *WorkersStatus) (int, bool) {
	if workers == nil || len(workers.Nodes) == 0 {
		return 0, false
	}

	count := 0
	for _, nodes := range workers.Nodes {
		count += len(nodes)
	}
	return count, true
}

func (w *monitor) updateLifecycle(wasUpdated wasUpdatedFn) *junitapi.JUnitTestCase {
	health := &junitapi.JUnitTestCase{
		Name: "[sig-cli][OCPFeatureGate:UpgradeStatus] oc adm upgrade status snapshots reflect the cluster upgrade lifecycle",
	}

	clusterUpdateCount, err := wasUpdated()
	if err != nil {
		health.FailureOutput = &junitapi.FailureOutput{
			Output: fmt.Sprintf("failed to determined whether the cluster was updated: %v", err),
		}
		return health
	}

	if clusterUpdateCount > 1 {
		health.SkipMessage = &junitapi.SkipMessage{
			Message: fmt.Sprintf("Cluster updated more than once (%d times)", clusterUpdateCount),
		}
		return health
	}

	if w.workerPoolPaused {
		health.SkipMessage = &junitapi.SkipMessage{
			Message: "MachineConfigPool/worker is paused",
		}
		return health
	}

	health.SkipMessage = &junitapi.SkipMessage{
		Message: "Test skipped because no oc adm upgrade status output was successfully collected",
	}

	type state string
	const (
		beforeUpdate             state = "before update"
		controlPlaneUpdating     state = "control plane updating"
		controlPlaneNodesUpdated state = "control plane nodes updated"
		controlPlaneUpdated      state = "control plane updated"
		afterUpdate              state = "after update"
	)

	type observation string
	const (
		notUpdating                      observation = "not updating"
		controlPlaneObservedUpdating     observation = "control plane updating"
		controlPlaneObservedNodesUpdated observation = "control plane nodes updated"
		controlPlaneObservedUpdated      observation = "control plane updated"
	)

	stateTransitions := map[state]map[observation]state{
		beforeUpdate: {
			notUpdating:                      beforeUpdate,
			controlPlaneObservedUpdating:     controlPlaneUpdating,
			controlPlaneObservedNodesUpdated: controlPlaneNodesUpdated,
			controlPlaneObservedUpdated:      controlPlaneUpdated,
		},
		controlPlaneUpdating: {
			notUpdating:                      afterUpdate,
			controlPlaneObservedUpdating:     controlPlaneUpdating,
			controlPlaneObservedNodesUpdated: controlPlaneNodesUpdated,
			controlPlaneObservedUpdated:      controlPlaneUpdated,
		},
		controlPlaneNodesUpdated: {
			notUpdating:                      afterUpdate,
			controlPlaneObservedNodesUpdated: controlPlaneNodesUpdated,
			controlPlaneObservedUpdated:      controlPlaneUpdated,
		},
		controlPlaneUpdated: {
			notUpdating:                 afterUpdate,
			controlPlaneObservedUpdated: controlPlaneUpdated,
		},
		afterUpdate: {
			notUpdating: afterUpdate,
			// TODO: MCO churn sometimes briefly tricks our code into thinking the cluster is updating, we'll tolerate for
			// now but we should try fixing this
			controlPlaneObservedNodesUpdated: controlPlaneUpdated,
		},
	}

	current := beforeUpdate
	failureOutputBuilder := strings.Builder{}

	// workerNodes is the most recent worker node count from a successfully
	// parsed status output that contained worker data. It is carried forward
	// across outputs without a worker section (notably the exact
	// "The cluster is not updating." output).
	workerNodes := 0
	workerNodesKnown := false
	// postUpdateWorkerNodes is the worker count captured when the lifecycle
	// entered afterUpdate. It is the baseline for recognizing post-update
	// worker scale-up.
	postUpdateWorkerNodes := 0
	postUpdateWorkerNodesKnown := false

	for _, observed := range w.ocAdmUpgradeStatusOutputModels {
		if observed.output == nil {
			// Failing to parse the output is handled in expectedLayout, so we can skip here
			continue
		}
		// We saw at least one successful execution of oc adm upgrade status, so we have data to process
		health.SkipMessage = nil

		observedWorkerNodes, observedWorkerNodesKnown := workerNodeCount(observed.output.workers)
		if observedWorkerNodesKnown {
			workerNodes = observedWorkerNodes
			workerNodesKnown = true
		}

		wroteOnce := false
		fail := func(message string) {
			if !wroteOnce {
				wroteOnce = true
				failureOutputBuilder.WriteString(fmt.Sprintf("\n===== %s\n", observed.when.Format(time.RFC3339)))
				failureOutputBuilder.WriteString(observed.output.rawOutput)
				failureOutputBuilder.WriteString(fmt.Sprintf("\n\n=> %s\n", message))
			}
		}

		if clusterUpdateCount == 0 {
			// TODO: MCO churn sometimes briefly tricks our code into thinking the cluster is updating, we'll tolerate for
			// now but we should try fixing this
			// if observed.output.updating || observed.output.controlPlane != nil || observed.output.workers != nil || observed.output.health != nil {
			// 	fail("Cluster did not update but oc adm upgrade status reported that it is updating")
			// }
			continue
		}

		controlPlane := observed.output.controlPlane

		o := notUpdating
		switch {
		case controlPlane != nil && controlPlane.Updated:
			o = controlPlaneObservedUpdated
		case controlPlane != nil && controlPlane.NodesUpdated:
			o = controlPlaneObservedNodesUpdated
		case observed.output.updating:
			o = controlPlaneObservedUpdating
		}

		// A completed control plane can legitimately be observed again after the
		// update finished while a newly scaled-up worker is still joining. Only
		// tolerate it when this sample demonstrably has more worker nodes than
		// the baseline captured on entering afterUpdate. A same-count sample
		// must keep failing so worker regressions are not masked.
		workerGrowthAfterUpdate := current == afterUpdate &&
			o == controlPlaneObservedUpdated &&
			postUpdateWorkerNodesKnown && observedWorkerNodesKnown &&
			observedWorkerNodes > postUpdateWorkerNodes

		fromCurrent := stateTransitions[current]
		next, ok := fromCurrent[o]
		if !ok && workerGrowthAfterUpdate {
			// Stay in afterUpdate so the whole joining window is tolerated,
			// including repeated samples with the same increased count.
			next, ok = afterUpdate, true
		}
		if !ok {
			fail(fmt.Sprintf("Unexpected observation '%s' in state '%s'", o, current))
		} else {
			if current != afterUpdate && next == afterUpdate {
				postUpdateWorkerNodes = workerNodes
				postUpdateWorkerNodesKnown = workerNodesKnown
			}
			current = next
		}
	}

	if failureOutputBuilder.Len() > 0 {
		health.FailureOutput = &junitapi.FailureOutput{
			Output: failureOutputBuilder.String(),
		}
	}

	return health
}
