package controller

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"orchestrator/model"
)

func (controller *Controller) Reconcile() {
	controller.mutex.Lock()
	defer controller.mutex.Unlock()

	changes := controller.newChangeSet()

	controller.checkNodes(changes)

	names := make([]string, 0, len(controller.applications))
	for name := range controller.applications {
		names = append(names, name)
	}

	slices.Sort(names)

	for _, name := range names {
		controller.reconcileApplication(controller.applications[name], changes)
	}

	controller.reconcileOrphans(changes)
	controller.redeliver(changes)
	controller.prune(changes)

	_ = controller.commit(changes)
}

func (controller *Controller) checkNodes(changes *changeSet) {
	for _, entry := range controller.nodes {
		if entry.node.Status != model.NodeReady {
			continue
		}

		lastSeen := entry.node.LastHeartbeat
		if lastSeen.Before(controller.startedAt) {
			lastSeen = controller.startedAt
		}

		if changes.now.Sub(lastSeen) <= controller.config.HeartbeatTimeout {
			continue
		}

		entry.node.Status = model.NodeUnreachable
		entry.queue = nil

		changes.putNode(&entry.node)
		changes.addEvent(model.EventNodeUnreachable, entry.node.ID,
			fmt.Sprintf("no heartbeat for %s", changes.now.Sub(lastSeen).Round(time.Second)))

		for _, instance := range controller.instances {
			if instance.NodeID != entry.node.ID {
				continue
			}

			switch {
			case instance.Status.Active():
				controller.markFailed(instance, "node unreachable", false, changes)
			case instance.Status == model.StatusStopping:
				controller.markStopped(instance, "node unreachable", changes)
			}
		}
	}
}

func (controller *Controller) reconcileApplication(application *model.Application, changes *changeSet) {
	var current, outdated []*model.Instance

	for _, instance := range controller.instances {
		if instance.ApplicationName != application.Name || !instance.Status.Active() {
			continue
		}

		if instance.SpecHash == application.SpecHash {
			current = append(current, instance)
		} else {
			outdated = append(outdated, instance)
		}
	}

	sortByAge(current)
	sortByAge(outdated)

	desired := application.Replicas
	readyCurrent := 0

	for _, instance := range current {
		if instance.Status == model.StatusRunning {
			readyCurrent++
		}
	}

	controller.resetBackoff(application.Name, readyCurrent, len(current)+len(outdated), changes.now)

	var outdatedRunning []*model.Instance

	for _, instance := range outdated {
		if instance.Status == model.StatusPending {
			controller.stop(instance, "superseded", changes)
		} else {
			outdatedRunning = append(outdatedRunning, instance)
		}
	}

	for len(outdatedRunning) > 0 && readyCurrent+len(outdatedRunning) > desired {
		controller.stop(outdatedRunning[0], "rolling update", changes)
		outdatedRunning = outdatedRunning[1:]
	}

	if excess := len(current) - desired; excess > 0 {
		slices.SortStableFunc(current, func(left, right *model.Instance) int {
			leftPending := left.Status == model.StatusPending
			rightPending := right.Status == model.StatusPending

			if leftPending != rightPending {
				if leftPending {
					return -1
				}

				return 1
			}

			return right.CreatedAt.Compare(left.CreatedAt)
		})

		for _, instance := range current[:excess] {
			controller.stop(instance, "scale down", changes)
		}

		return
	}

	missing := desired - len(current)

	if len(outdatedRunning) > 0 {
		surge := desired + 1 - (len(current) + len(outdatedRunning))
		missing = min(missing, surge)
	}

	if missing > 0 {
		controller.startInstances(application, missing, changes)
	}
}

func (controller *Controller) reconcileOrphans(changes *changeSet) {
	for id, instance := range controller.instances {
		if _, exists := controller.applications[instance.ApplicationName]; exists {
			continue
		}

		switch {
		case instance.Status.Active():
			controller.stop(instance, "deleted", changes)
		case instance.Status.Terminal():
			controller.forget(id, changes)
		}
	}
}

func (controller *Controller) redeliver(changes *changeSet) {
	for id, instance := range controller.instances {
		entry := controller.nodes[instance.NodeID]
		if entry == nil || entry.node.Status != model.NodeReady {
			continue
		}

		delivery := controller.deliveries[id]
		due := delivery == nil || changes.now.Sub(delivery.sentAt) > controller.config.CommandRetry

		switch instance.Status {
		case model.StatusPending:
			if delivery != nil && delivery.acknowledged || !due {
				continue
			}

			application := controller.applications[instance.ApplicationName]
			if application == nil || application.SpecHash != instance.SpecHash {
				continue
			}

			controller.enqueue(entry, model.Command{
				Type:       model.CommandStart,
				InstanceID: id,
				Spec:       application.LaunchSpec(),
			}, changes.now)

		case model.StatusStopping:
			if delivery != nil && delivery.stopAcknowledged || !due {
				continue
			}

			controller.enqueue(entry, model.Command{Type: model.CommandStop, InstanceID: id}, changes.now)
		}
	}
}

func (controller *Controller) prune(changes *changeSet) {
	terminal := map[string][]*model.Instance{}

	for _, instance := range controller.instances {
		if instance.Status.Terminal() {
			terminal[instance.ApplicationName] = append(terminal[instance.ApplicationName], instance)
		}
	}

	for _, instances := range terminal {
		if len(instances) <= controller.config.KeepTerminal {
			continue
		}

		slices.SortFunc(instances, func(left, right *model.Instance) int {
			return right.UpdatedAt.Compare(left.UpdatedAt)
		})

		for _, instance := range instances[controller.config.KeepTerminal:] {
			controller.forget(instance.ID, changes)
		}
	}
}

func (controller *Controller) forget(id string, changes *changeSet) {
	delete(controller.instances, id)
	delete(controller.deliveries, id)
	delete(changes.instances, id)

	changes.deletedInstances = append(changes.deletedInstances, id)
}

func (controller *Controller) startInstances(application *model.Application, count int, changes *changeSet) {
	if backoff := controller.backoffs[application.Name]; backoff != nil && changes.now.Before(backoff.notBefore) {
		controller.wakeUpAt(backoff.notBefore)

		return
	}

	for range count {
		entry := controller.schedule(application)
		if entry == nil {
			if !controller.unschedulable[application.Name] {
				controller.unschedulable[application.Name] = true
				changes.addEvent(model.EventSchedulingFailed, application.Name, "no node available")
			}

			return
		}

		delete(controller.unschedulable, application.Name)

		instance := &model.Instance{
			ID:              controller.newInstanceID(application.Name),
			ApplicationName: application.Name,
			NodeID:          entry.node.ID,
			Version:         application.Version,
			SpecHash:        application.SpecHash,
			Status:          model.StatusPending,
			CreatedAt:       changes.now,
		}
		instance.RestartCount = controller.inheritRestarts(application.Name, instance.ID, changes)

		controller.instances[instance.ID] = instance

		changes.putInstance(instance)
		changes.addEvent(model.EventInstanceScheduled, instance.ID, "scheduled on "+entry.node.ID)

		controller.enqueue(entry, model.Command{
			Type:       model.CommandStart,
			InstanceID: instance.ID,
			Spec:       application.LaunchSpec(),
		}, changes.now)
	}
}

func (controller *Controller) inheritRestarts(applicationName, replacementID string, changes *changeSet) int {
	var previous *model.Instance

	for _, instance := range controller.instances {
		if instance.ApplicationName == applicationName &&
			instance.Status == model.StatusFailed &&
			instance.ReplacedBy == "" &&
			(previous == nil || instance.UpdatedAt.After(previous.UpdatedAt)) {
			previous = instance
		}
	}

	if previous == nil {
		return 0
	}

	previous.ReplacedBy = replacementID
	changes.putInstance(previous)

	return previous.RestartCount + 1
}

func (controller *Controller) stop(instance *model.Instance, reason string, changes *changeSet) {
	entry := controller.nodes[instance.NodeID]
	if entry == nil || entry.node.Status != model.NodeReady {
		controller.markStopped(instance, reason, changes)

		return
	}

	instance.Status = model.StatusStopping
	instance.Message = reason

	changes.putInstance(instance)
	changes.addEvent(model.EventInstanceStopping, instance.ID, reason)

	controller.enqueue(entry, model.Command{Type: model.CommandStop, InstanceID: instance.ID}, changes.now)
}

func (controller *Controller) markStopped(instance *model.Instance, reason string, changes *changeSet) {
	instance.Status = model.StatusStopped
	instance.PID = 0

	if reason != "" {
		instance.Message = reason
	}

	changes.putInstance(instance)
	changes.addEvent(model.EventInstanceStopped, instance.ID, "stopped")
}

func (controller *Controller) markFailed(instance *model.Instance, reason string, countBackoff bool, changes *changeSet) {
	instance.Status = model.StatusFailed
	instance.PID = 0
	instance.Message = reason

	changes.putInstance(instance)
	changes.addEvent(model.EventInstanceFailed, instance.ID, reason)

	if !countBackoff {
		return
	}

	if _, exists := controller.applications[instance.ApplicationName]; exists {
		controller.recordFailure(instance.ApplicationName, changes.now)
	}
}

func (controller *Controller) enqueue(entry *nodeEntry, command model.Command, now time.Time) {
	queue := entry.queue[:0]
	skip := false

	for _, existing := range entry.queue {
		if existing.InstanceID == command.InstanceID {
			switch {
			case existing.Type == command.Type || existing.Type == model.CommandStop:
				skip = true
			case command.Type == model.CommandStop:
				continue
			}
		}

		queue = append(queue, existing)
	}

	entry.queue = queue

	if skip {
		return
	}

	entry.queue = append(entry.queue, command)

	delivery := controller.deliveries[command.InstanceID]
	if delivery == nil {
		delivery = &commandState{}
		controller.deliveries[command.InstanceID] = delivery
	}

	delivery.sentAt = now

	if command.Type == model.CommandStop {
		delivery.stopAcknowledged = false
	}

	select {
	case entry.wake <- struct{}{}:
	default:
	}
}

func (controller *Controller) wakeUpAt(moment time.Time) {
	if !controller.wakeAt.IsZero() && controller.wakeAt.After(controller.now()) && !moment.Before(controller.wakeAt) {
		return
	}

	controller.wakeAt = moment

	time.AfterFunc(time.Until(moment), controller.Trigger)
}

func sortByAge(instances []*model.Instance) {
	slices.SortFunc(instances, func(left, right *model.Instance) int {
		if result := left.CreatedAt.Compare(right.CreatedAt); result != 0 {
			return result
		}

		return cmp.Compare(left.ID, right.ID)
	})
}
