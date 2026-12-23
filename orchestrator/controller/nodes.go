package controller

import (
	"context"
	"fmt"
	"time"

	"orchestrator/model"
)

const heartbeatPersistInterval = 30 * time.Second

func (controller *Controller) RegisterNode(id string, request model.RegisterRequest) (model.Node, error) {
	if !model.ValidID(id) {
		return model.Node{}, fmt.Errorf("%w: invalid node id %q", ErrInvalid, id)
	}

	controller.mutex.Lock()
	defer controller.mutex.Unlock()

	changes := controller.newChangeSet()

	entry := controller.nodes[id]
	if entry == nil {
		entry = newNodeEntry(model.Node{ID: id, RegisteredAt: changes.now})
		controller.nodes[id] = entry
	}

	entry.node.Address = request.Address
	entry.node.Capacity = request.Capacity
	entry.node.Status = model.NodeReady
	entry.node.LastHeartbeat = changes.now
	entry.session = request.Session
	entry.lastSequence = 0
	entry.lastPersisted = changes.now

	changes.putNode(&entry.node)
	changes.addEvent(model.EventNodeRegistered, id, "registered from "+request.Address)

	if err := controller.commit(changes); err != nil {
		return model.Node{}, err
	}

	controller.Trigger()

	node := entry.node
	node.AvailableCapacity = controller.available(entry)

	return node, nil
}

func (controller *Controller) Poll(requestContext context.Context, nodeID string, request model.PollRequest, wait bool) (model.PollResponse, error) {
	controller.mutex.Lock()

	entry := controller.nodes[nodeID]
	if entry == nil {
		controller.mutex.Unlock()

		return model.PollResponse{}, ErrUnknownNode
	}

	changes := controller.newChangeSet()
	controller.heartbeat(entry, changes)
	controller.applyReport(entry, request, changes)
	_ = controller.commit(changes)

	commands := entry.take()

	var release chan struct{}

	if len(commands) == 0 && wait {
		if entry.release != nil {
			close(entry.release)
		}

		entry.release = make(chan struct{})
		release = entry.release
	}

	controller.mutex.Unlock()
	controller.Trigger()

	if len(commands) > 0 || !wait {
		return model.PollResponse{Commands: commands}, nil
	}

	timer := time.NewTimer(controller.config.PollTimeout)
	defer timer.Stop()

	for {
		select {
		case <-requestContext.Done():
			return model.PollResponse{}, requestContext.Err()

		case <-timer.C:
			return model.PollResponse{Commands: []model.Command{}}, nil

		case <-release:
			return model.PollResponse{Commands: []model.Command{}}, nil

		case <-entry.wake:
			controller.mutex.Lock()

			commands = entry.take()
			if len(commands) > 0 && entry.release == release {
				entry.release = nil
			}

			controller.mutex.Unlock()

			if len(commands) > 0 {
				return model.PollResponse{Commands: commands}, nil
			}
		}
	}
}

func (entry *nodeEntry) take() []model.Command {
	commands := entry.queue
	entry.queue = nil

	if commands == nil {
		commands = []model.Command{}
	}

	return commands
}

func (controller *Controller) heartbeat(entry *nodeEntry, changes *changeSet) {
	entry.node.LastHeartbeat = changes.now

	if entry.node.Status != model.NodeReady {
		entry.node.Status = model.NodeReady
		entry.lastPersisted = changes.now

		changes.putNode(&entry.node)
		changes.addEvent(model.EventNodeReady, entry.node.ID, "reachable again")

		return
	}

	if changes.now.Sub(entry.lastPersisted) >= heartbeatPersistInterval {
		changes.putNode(&entry.node)
		entry.lastPersisted = changes.now
	}
}

func (controller *Controller) applyReport(entry *nodeEntry, request model.PollRequest, changes *changeSet) {
	if request.Session != entry.session {
		entry.session = request.Session
		entry.lastSequence = 0
	}

	if request.Sequence != 0 && request.Sequence <= entry.lastSequence {
		return
	}

	entry.lastSequence = request.Sequence

	reportedIDs := make(map[string]bool, len(request.Instances))

	for _, report := range request.Instances {
		if !model.ValidID(report.ID) {
			continue
		}

		reportedIDs[report.ID] = true

		instance := controller.instances[report.ID]
		if instance == nil || instance.NodeID != entry.node.ID {
			if report.Status.Active() {
				controller.enqueue(entry, model.Command{Type: model.CommandStop, InstanceID: report.ID}, changes.now)
			}

			continue
		}

		controller.applyInstanceReport(entry, instance, report, changes)
	}

	for id, instance := range controller.instances {
		if instance.NodeID != entry.node.ID || reportedIDs[id] {
			continue
		}

		delivery := controller.deliveries[id]

		switch {
		case instance.Status == model.StatusRunning,
			instance.Status == model.StatusPending && delivery != nil && delivery.acknowledged:
			controller.markFailed(instance, "instance missing", false, changes)

		case instance.Status == model.StatusStopping:
			controller.markStopped(instance, "", changes)
		}
	}
}

func (controller *Controller) applyInstanceReport(entry *nodeEntry, instance *model.Instance, report model.InstanceReport, changes *changeSet) {
	delivery := controller.deliveries[instance.ID]
	if delivery == nil {
		delivery = &commandState{sentAt: changes.now}
		controller.deliveries[instance.ID] = delivery
	}

	delivery.acknowledged = true

	changed := false

	if report.PID != 0 && report.PID != instance.PID {
		instance.PID = report.PID
		changed = true
	}

	if report.Port != 0 && report.Port != instance.Port {
		instance.Port = report.Port
		changed = true
	}

	if !report.StartedAt.IsZero() && !report.StartedAt.Equal(instance.StartedAt) {
		instance.StartedAt = report.StartedAt
		changed = true
	}

	switch {
	case instance.Status.Terminal():
		if report.Status.Active() {
			controller.enqueue(entry, model.Command{Type: model.CommandStop, InstanceID: instance.ID}, changes.now)
		}

		changed = false

	case instance.Status == model.StatusStopping:
		switch {
		case report.Status == model.StatusStopping:
			delivery.stopAcknowledged = true

		case report.Status.Terminal():
			delivery.stopAcknowledged = true
			controller.markStopped(instance, "", changes)

			return
		}

	default:
		switch report.Status {
		case model.StatusRunning:
			if instance.Status != model.StatusRunning {
				instance.Status = model.StatusRunning
				instance.Message = ""
				changed = true

				changes.addEvent(model.EventInstanceRunning, instance.ID, fmt.Sprintf(
					"running on port %d after %s",
					instance.Port, changes.now.Sub(instance.CreatedAt).Round(time.Millisecond)))
			}

		case model.StatusStopping:
			instance.Status = model.StatusStopping
			instance.Message = report.Message
			delivery.stopAcknowledged = true
			changed = true

		case model.StatusFailed, model.StatusStopped:
			message := report.Message
			if message == "" {
				message = "process terminated"
			}

			controller.markFailed(instance, message, true, changes)

			return
		}
	}

	if changed {
		changes.putInstance(instance)
	}
}
