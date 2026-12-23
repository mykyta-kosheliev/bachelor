package model

import "time"

type CommandType string

const (
	CommandStart CommandType = "START"
	CommandStop  CommandType = "STOP"
)

type LaunchSpec struct {
	Application   string            `json:"application"`
	Version       string            `json:"version"`
	Command       string            `json:"command"`
	Args          []string          `json:"args,omitempty"`
	WorkingDir    string            `json:"working_dir,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	CPUMillicores int64             `json:"cpu_millicores,omitempty"`
	MemoryMB      int               `json:"memory_mb,omitempty"`
	HealthCheck   HealthCheck       `json:"health_check"`
}

type Command struct {
	Type       CommandType `json:"type"`
	InstanceID string      `json:"instance_id"`
	Spec       *LaunchSpec `json:"spec,omitempty"`
}

type InstanceReport struct {
	ID          string         `json:"id"`
	Application string         `json:"application,omitempty"`
	Version     string         `json:"version,omitempty"`
	Status      InstanceStatus `json:"status"`
	PID         int            `json:"pid,omitempty"`
	Port        int            `json:"port,omitempty"`
	Message     string         `json:"message,omitempty"`
	StartedAt   time.Time      `json:"started_at,omitzero"`
}

type RegisterRequest struct {
	Address  string   `json:"address"`
	Session  string   `json:"session"`
	Capacity Capacity `json:"capacity"`
}

type PollRequest struct {
	Session   string           `json:"session"`
	Sequence  uint64           `json:"sequence"`
	Instances []InstanceReport `json:"instances"`
}

type PollResponse struct {
	Commands []Command `json:"commands"`
}

type ErrorResponse struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

type ApplyResponse struct {
	Result      string      `json:"result"`
	Application Application `json:"application"`
}

const (
	ErrCodeUnknownNode  = "unknown_node"
	ErrCodeNotFound     = "not_found"
	ErrCodeInvalid      = "invalid"
	ErrCodeUnauthorized = "unauthorized"
)
