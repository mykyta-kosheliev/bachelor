package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

type InstanceStatus string

const (
	StatusPending  InstanceStatus = "pending"
	StatusRunning  InstanceStatus = "running"
	StatusStopping InstanceStatus = "stopping"
	StatusStopped  InstanceStatus = "stopped"
	StatusFailed   InstanceStatus = "failed"
)

func (status InstanceStatus) Active() bool {
	return status == StatusPending || status == StatusRunning
}

func (status InstanceStatus) Terminal() bool {
	return status == StatusStopped || status == StatusFailed
}

type NodeStatus string

const (
	NodeReady       NodeStatus = "ready"
	NodeUnreachable NodeStatus = "unreachable"
)

type Resources struct {
	CPU      CPUQuantity `json:"cpu,omitempty" yaml:"cpu,omitempty"`
	MemoryMB int         `json:"memory_mb,omitempty" yaml:"memory_mb,omitempty"`
}

type HealthCheck struct {
	Path            string `json:"path,omitempty" yaml:"path,omitempty"`
	Port            int    `json:"port,omitempty" yaml:"port,omitempty"`
	IntervalSeconds int    `json:"interval_seconds,omitempty" yaml:"interval_seconds,omitempty"`
	Threshold       int    `json:"threshold,omitempty" yaml:"threshold,omitempty"`
}

type Application struct {
	ID          string            `json:"id" yaml:"id,omitempty"`
	Name        string            `json:"name" yaml:"name,omitempty"`
	Version     string            `json:"version" yaml:"version"`
	Command     string            `json:"command" yaml:"command"`
	Args        []string          `json:"args,omitempty" yaml:"args,omitempty"`
	WorkingDir  string            `json:"working_dir,omitempty" yaml:"working_dir,omitempty"`
	Env         map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	Replicas    int               `json:"replicas" yaml:"replicas"`
	Resources   Resources         `json:"resources" yaml:"resources,omitempty"`
	HealthCheck HealthCheck       `json:"health_check" yaml:"health_check,omitempty"`

	SpecHash  string    `json:"spec_hash" yaml:"-"`
	CreatedAt time.Time `json:"created_at" yaml:"-"`
	UpdatedAt time.Time `json:"updated_at" yaml:"-"`
}

func (application *Application) ApplyDefaults() {
	if application.HealthCheck.Path == "" {
		return
	}

	if application.HealthCheck.IntervalSeconds == 0 {
		application.HealthCheck.IntervalSeconds = 5
	}

	if application.HealthCheck.Threshold == 0 {
		application.HealthCheck.Threshold = 3
	}
}

func (application *Application) ComputeSpecHash() string {
	cpuMillicores, _ := application.Resources.CPU.Millicores()

	payload := struct {
		Version       string            `json:"version"`
		Command       string            `json:"command"`
		Args          []string          `json:"args"`
		WorkingDir    string            `json:"working_dir"`
		Env           map[string]string `json:"env"`
		CPUMillicores int64             `json:"cpu_millicores"`
		MemoryMB      int               `json:"memory_mb"`
		HealthCheck   HealthCheck       `json:"health_check"`
	}{
		application.Version,
		application.Command,
		application.Args,
		application.WorkingDir,
		application.Env,
		cpuMillicores,
		application.Resources.MemoryMB,
		application.HealthCheck,
	}

	encoded, _ := json.Marshal(payload)
	digest := sha256.Sum256(encoded)

	return hex.EncodeToString(digest[:8])
}

func (application *Application) LaunchSpec() *LaunchSpec {
	cpuMillicores, _ := application.Resources.CPU.Millicores()

	environment := make(map[string]string, len(application.Env))
	for key, value := range application.Env {
		environment[key] = value
	}

	return &LaunchSpec{
		Application:   application.Name,
		Version:       application.Version,
		Command:       application.Command,
		Args:          append([]string(nil), application.Args...),
		WorkingDir:    application.WorkingDir,
		Env:           environment,
		CPUMillicores: cpuMillicores,
		MemoryMB:      application.Resources.MemoryMB,
		HealthCheck:   application.HealthCheck,
	}
}

type Capacity struct {
	CPUCores float64 `json:"cpu_cores"`
	MemoryMB int     `json:"memory_mb"`
}

type Node struct {
	ID                string     `json:"id"`
	Address           string     `json:"address"`
	LastHeartbeat     time.Time  `json:"last_heartbeat"`
	Status            NodeStatus `json:"status"`
	Capacity          Capacity   `json:"capacity"`
	AvailableCapacity Capacity   `json:"available_capacity"`
	RegisteredAt      time.Time  `json:"registered_at"`
}

type Instance struct {
	ID              string         `json:"id"`
	ApplicationName string         `json:"application_name"`
	NodeID          string         `json:"node_id"`
	Version         string         `json:"version"`
	SpecHash        string         `json:"spec_hash"`
	Status          InstanceStatus `json:"status"`
	PID             int            `json:"pid"`
	Port            int            `json:"port"`
	RestartCount    int            `json:"restart_count"`
	Message         string         `json:"message,omitempty"`
	ReplacedBy      string         `json:"replaced_by,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	StartedAt       time.Time      `json:"started_at,omitzero"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

type Event struct {
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Reference string    `json:"reference"`
	Message   string    `json:"message"`
}

const (
	EventApplicationCreated = "ApplicationCreated"
	EventApplicationUpdated = "ApplicationUpdated"
	EventApplicationDeleted = "ApplicationDeleted"
	EventInstanceScheduled  = "InstanceScheduled"
	EventInstanceRunning    = "InstanceRunning"
	EventInstanceStopping   = "InstanceStopping"
	EventInstanceStopped    = "InstanceStopped"
	EventInstanceFailed     = "InstanceFailed"
	EventSchedulingFailed   = "SchedulingFailed"
	EventNodeRegistered     = "NodeRegistered"
	EventNodeReady          = "NodeReady"
	EventNodeUnreachable    = "NodeUnreachable"
)

type ApplicationSummary struct {
	Desired   int  `json:"desired"`
	Ready     int  `json:"ready"`
	UpToDate  int  `json:"up_to_date"`
	Active    int  `json:"active"`
	Stopping  int  `json:"stopping"`
	Failed    int  `json:"failed"`
	Converged bool `json:"converged"`
}

type ApplicationStatus struct {
	Application
	Status    ApplicationSummary `json:"status"`
	Instances []Instance         `json:"instances,omitempty"`
}
