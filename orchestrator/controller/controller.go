package controller

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"orchestrator/model"
	"orchestrator/store"
)

var (
	ErrNotFound    = errors.New("not found")
	ErrInvalid     = errors.New("invalid specification")
	ErrUnknownNode = errors.New("unknown node")
)

type Config struct {
	HeartbeatTimeout  time.Duration
	PollTimeout       time.Duration
	ReconcileInterval time.Duration
	BackoffBase       time.Duration
	BackoffMax        time.Duration
	BackoffReset      time.Duration
	CommandRetry      time.Duration
	KeepTerminal      int
	Logger            *slog.Logger
}

func DefaultConfig() Config {
	return Config{
		ReconcileInterval: time.Second,
		BackoffBase:       time.Second,
		CommandRetry:      10 * time.Second,
		KeepTerminal:      5,
	}
}

type Controller struct {
	config    Config
	logger    *slog.Logger
	storage   *store.Store
	startedAt time.Time
	now       func() time.Time

	trigger chan struct{}

	mutex         sync.Mutex
	applications  map[string]*model.Application
	nodes         map[string]*nodeEntry
	instances     map[string]*model.Instance
	deliveries    map[string]*commandState
	backoffs      map[string]*backoffState
	unschedulable map[string]bool
	wakeAt        time.Time
}

type nodeEntry struct {
	node          model.Node
	session       string
	lastSequence  uint64
	lastPersisted time.Time
	queue         []model.Command
	wake          chan struct{}
	release       chan struct{}
}

type commandState struct {
	acknowledged     bool
	stopAcknowledged bool
	sentAt           time.Time
}

func New(storage *store.Store, config Config) (*Controller, error) {
	defaults := DefaultConfig()

	if config.HeartbeatTimeout <= 0 || config.PollTimeout <= 0 || config.BackoffMax <= 0 || config.BackoffReset <= 0 {
		return nil, errors.New("heartbeat timeout, poll timeout, backoff max and backoff reset must be positive")
	}

	if config.ReconcileInterval <= 0 {
		config.ReconcileInterval = defaults.ReconcileInterval
	}

	if config.BackoffBase <= 0 {
		config.BackoffBase = defaults.BackoffBase
	}

	if config.CommandRetry <= 0 {
		config.CommandRetry = defaults.CommandRetry
	}

	if config.KeepTerminal <= 0 {
		config.KeepTerminal = defaults.KeepTerminal
	}

	if config.Logger == nil {
		config.Logger = slog.Default()
	}

	controller := &Controller{
		config:        config,
		logger:        config.Logger,
		storage:       storage,
		now:           time.Now,
		trigger:       make(chan struct{}, 1),
		applications:  map[string]*model.Application{},
		nodes:         map[string]*nodeEntry{},
		instances:     map[string]*model.Instance{},
		deliveries:    map[string]*commandState{},
		backoffs:      map[string]*backoffState{},
		unschedulable: map[string]bool{},
	}

	state, err := storage.Load()
	if err != nil {
		return nil, fmt.Errorf("load state: %w", err)
	}

	for index := range state.Applications {
		application := state.Applications[index]
		controller.applications[application.Name] = &application
	}

	for _, node := range state.Nodes {
		controller.nodes[node.ID] = newNodeEntry(node)
	}

	for index := range state.Instances {
		instance := state.Instances[index]
		controller.instances[instance.ID] = &instance
	}

	controller.startedAt = controller.now()

	controller.logger.Info("state loaded",
		"applications", len(controller.applications),
		"nodes", len(controller.nodes),
		"instances", len(controller.instances))

	return controller, nil
}

func newNodeEntry(node model.Node) *nodeEntry {
	return &nodeEntry{node: node, wake: make(chan struct{}, 1)}
}

func (controller *Controller) Run(runContext context.Context) {
	ticker := time.NewTicker(controller.config.ReconcileInterval)
	defer ticker.Stop()

	for {
		select {
		case <-runContext.Done():
			return
		case <-ticker.C:
		case <-controller.trigger:
		}

		controller.Reconcile()
	}
}

func (controller *Controller) Trigger() {
	select {
	case controller.trigger <- struct{}{}:
	default:
	}
}

type ApplyResult string

const (
	ResultCreated   ApplyResult = "created"
	ResultUpdated   ApplyResult = "updated"
	ResultUnchanged ApplyResult = "unchanged"
)

func (controller *Controller) ApplyApplication(specification model.Application) (model.Application, ApplyResult, error) {
	specification.ApplyDefaults()

	if err := specification.Validate(); err != nil {
		return model.Application{}, "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	specification.SpecHash = specification.ComputeSpecHash()

	controller.mutex.Lock()
	defer controller.mutex.Unlock()

	now := controller.now()
	changes := controller.newChangeSet()
	result := ResultCreated

	previous, exists := controller.applications[specification.Name]

	if exists {
		if previous.SpecHash == specification.SpecHash && previous.Replicas == specification.Replicas {
			return *previous, ResultUnchanged, nil
		}

		result = ResultUpdated
		specification.ID = previous.ID
		specification.CreatedAt = previous.CreatedAt

		if previous.SpecHash != specification.SpecHash {
			changes.addEvent(model.EventApplicationUpdated, specification.Name, fmt.Sprintf(
				"version %s -> %s, replicas %d -> %d",
				previous.Version, specification.Version, previous.Replicas, specification.Replicas))
		} else {
			changes.addEvent(model.EventApplicationUpdated, specification.Name,
				fmt.Sprintf("replicas %d -> %d", previous.Replicas, specification.Replicas))
		}
	} else {
		specification.ID = newID()
		specification.CreatedAt = now

		changes.addEvent(model.EventApplicationCreated, specification.Name,
			fmt.Sprintf("version %s, replicas %d", specification.Version, specification.Replicas))
	}

	specification.UpdatedAt = now

	application := specification
	changes.applications = append(changes.applications, &application)

	if err := controller.commit(changes); err != nil {
		return model.Application{}, "", err
	}

	if exists && previous.SpecHash != application.SpecHash {
		delete(controller.backoffs, application.Name)
	}

	controller.applications[application.Name] = &application
	delete(controller.unschedulable, application.Name)
	controller.Trigger()

	return application, result, nil
}

func (controller *Controller) DeleteApplication(name string) error {
	controller.mutex.Lock()
	defer controller.mutex.Unlock()

	if _, exists := controller.applications[name]; !exists {
		return ErrNotFound
	}

	changes := controller.newChangeSet()
	changes.deletedApplications = append(changes.deletedApplications, name)
	changes.addEvent(model.EventApplicationDeleted, name, "deleted")

	if err := controller.commit(changes); err != nil {
		return err
	}

	delete(controller.applications, name)
	delete(controller.backoffs, name)
	delete(controller.unschedulable, name)
	controller.Trigger()

	return nil
}

func (controller *Controller) ListApplications() []model.ApplicationStatus {
	controller.mutex.Lock()
	defer controller.mutex.Unlock()

	statuses := make([]model.ApplicationStatus, 0, len(controller.applications))

	for _, application := range controller.applications {
		statuses = append(statuses, model.ApplicationStatus{
			Application: *application,
			Status:      controller.summary(application),
		})
	}

	slices.SortFunc(statuses, func(left, right model.ApplicationStatus) int {
		return cmp.Compare(left.Name, right.Name)
	})

	return statuses
}

func (controller *Controller) GetApplication(name string) (model.ApplicationStatus, error) {
	controller.mutex.Lock()
	defer controller.mutex.Unlock()

	application, exists := controller.applications[name]
	if !exists {
		return model.ApplicationStatus{}, ErrNotFound
	}

	status := model.ApplicationStatus{Application: *application, Status: controller.summary(application)}

	for _, instance := range controller.instances {
		if instance.ApplicationName == name {
			status.Instances = append(status.Instances, *instance)
		}
	}

	sortInstances(status.Instances)

	return status, nil
}

func (controller *Controller) summary(application *model.Application) model.ApplicationSummary {
	summary := model.ApplicationSummary{Desired: application.Replicas}

	for _, instance := range controller.instances {
		if instance.ApplicationName != application.Name {
			continue
		}

		switch instance.Status {
		case model.StatusRunning:
			summary.Ready++
		case model.StatusStopping:
			summary.Stopping++
		case model.StatusFailed:
			summary.Failed++
		}

		if instance.Status.Active() {
			summary.Active++

			if instance.SpecHash == application.SpecHash {
				summary.UpToDate++
			}
		}
	}

	summary.Converged = summary.Ready == summary.Desired &&
		summary.UpToDate == summary.Desired &&
		summary.Active == summary.Desired &&
		summary.Stopping == 0

	return summary
}

func (controller *Controller) ListInstances() []model.Instance {
	controller.mutex.Lock()
	defer controller.mutex.Unlock()

	instances := make([]model.Instance, 0, len(controller.instances))

	for _, instance := range controller.instances {
		instances = append(instances, *instance)
	}

	sortInstances(instances)

	return instances
}

func (controller *Controller) GetInstance(id string) (model.Instance, error) {
	controller.mutex.Lock()
	defer controller.mutex.Unlock()

	instance, exists := controller.instances[id]
	if !exists {
		return model.Instance{}, ErrNotFound
	}

	return *instance, nil
}

func (controller *Controller) ListNodes() []model.Node {
	controller.mutex.Lock()
	defer controller.mutex.Unlock()

	nodes := make([]model.Node, 0, len(controller.nodes))

	for _, entry := range controller.nodes {
		node := entry.node
		node.AvailableCapacity = controller.available(entry)
		nodes = append(nodes, node)
	}

	slices.SortFunc(nodes, func(left, right model.Node) int {
		return cmp.Compare(left.ID, right.ID)
	})

	return nodes
}

func (controller *Controller) Events(limit int) ([]model.Event, error) {
	return controller.storage.Events(limit)
}

func sortInstances(instances []model.Instance) {
	slices.SortFunc(instances, func(left, right model.Instance) int {
		if result := cmp.Compare(left.ApplicationName, right.ApplicationName); result != 0 {
			return result
		}

		if result := left.CreatedAt.Compare(right.CreatedAt); result != 0 {
			return result
		}

		return cmp.Compare(left.ID, right.ID)
	})
}

type changeSet struct {
	applications        []*model.Application
	deletedApplications []string
	instances           map[string]*model.Instance
	deletedInstances    []string
	nodes               map[string]*model.Node
	events              []model.Event
	now                 time.Time
}

func (controller *Controller) newChangeSet() *changeSet {
	return &changeSet{
		instances: map[string]*model.Instance{},
		nodes:     map[string]*model.Node{},
		now:       controller.now(),
	}
}

func (changes *changeSet) putInstance(instance *model.Instance) {
	instance.UpdatedAt = changes.now
	changes.instances[instance.ID] = instance
}

func (changes *changeSet) putNode(node *model.Node) {
	changes.nodes[node.ID] = node
}

func (changes *changeSet) addEvent(eventType, reference, message string) {
	changes.events = append(changes.events, model.Event{
		Timestamp: changes.now,
		Type:      eventType,
		Reference: reference,
		Message:   message,
	})
}

func (changes *changeSet) empty() bool {
	return len(changes.applications) == 0 &&
		len(changes.deletedApplications) == 0 &&
		len(changes.instances) == 0 &&
		len(changes.deletedInstances) == 0 &&
		len(changes.nodes) == 0 &&
		len(changes.events) == 0
}

func (controller *Controller) commit(changes *changeSet) error {
	if changes.empty() {
		return nil
	}

	err := controller.storage.Update(func(transaction *store.Tx) error {
		for _, application := range changes.applications {
			if err := transaction.PutApplication(application); err != nil {
				return err
			}
		}

		for _, name := range changes.deletedApplications {
			if err := transaction.DeleteApplication(name); err != nil {
				return err
			}
		}

		for _, node := range changes.nodes {
			if err := transaction.PutNode(node); err != nil {
				return err
			}
		}

		for _, instance := range changes.instances {
			if err := transaction.PutInstance(instance); err != nil {
				return err
			}
		}

		for _, id := range changes.deletedInstances {
			if err := transaction.DeleteInstance(id); err != nil {
				return err
			}
		}

		for index := range changes.events {
			if err := transaction.AddEvent(&changes.events[index]); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		controller.logger.Error("persist failed", "err", err)

		return fmt.Errorf("persist state: %w", err)
	}

	for _, event := range changes.events {
		controller.logger.Info(event.Message, "event", event.Type, "reference", event.Reference)
	}

	return nil
}

func newID() string {
	randomBytes := make([]byte, 8)
	_, _ = rand.Read(randomBytes)

	return hex.EncodeToString(randomBytes)
}

func (controller *Controller) newInstanceID(applicationName string) string {
	for {
		randomBytes := make([]byte, 5)
		_, _ = rand.Read(randomBytes)

		id := applicationName + "-" + hex.EncodeToString(randomBytes)

		if _, taken := controller.instances[id]; !taken {
			return id
		}
	}
}
