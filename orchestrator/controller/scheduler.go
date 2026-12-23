package controller

import (
	"cmp"
	"slices"

	"orchestrator/model"
)

type scheduleCandidate struct {
	entry            *nodeEntry
	applicationCount int
	totalCount       int
}

func (controller *Controller) schedule(application *model.Application) *nodeEntry {
	var candidates []scheduleCandidate

	for _, entry := range controller.nodes {
		if entry.node.Status != model.NodeReady {
			continue
		}

		required := application.Resources.MemoryMB
		if required > 0 && entry.node.Capacity.MemoryMB > 0 && controller.available(entry).MemoryMB < required {
			continue
		}

		candidate := scheduleCandidate{entry: entry}

		for _, instance := range controller.instances {
			if instance.NodeID != entry.node.ID || !occupies(instance.Status) {
				continue
			}

			candidate.totalCount++

			if instance.ApplicationName == application.Name {
				candidate.applicationCount++
			}
		}

		candidates = append(candidates, candidate)
	}

	if len(candidates) == 0 {
		return nil
	}

	best := slices.MinFunc(candidates, func(left, right scheduleCandidate) int {
		if result := cmp.Compare(left.applicationCount, right.applicationCount); result != 0 {
			return result
		}

		if result := cmp.Compare(left.totalCount, right.totalCount); result != 0 {
			return result
		}

		return cmp.Compare(left.entry.node.ID, right.entry.node.ID)
	})

	return best.entry
}

func (controller *Controller) available(entry *nodeEntry) model.Capacity {
	remaining := entry.node.Capacity

	for _, instance := range controller.instances {
		if instance.NodeID != entry.node.ID || !occupies(instance.Status) {
			continue
		}

		application := controller.applications[instance.ApplicationName]
		if application == nil {
			continue
		}

		cpuMillicores, _ := application.Resources.CPU.Millicores()

		remaining.CPUCores -= float64(cpuMillicores) / 1000
		remaining.MemoryMB -= application.Resources.MemoryMB
	}

	return remaining
}

func occupies(status model.InstanceStatus) bool {
	return status.Active() || status == model.StatusStopping
}
