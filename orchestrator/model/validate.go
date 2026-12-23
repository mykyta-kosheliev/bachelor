package model

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	namePattern            = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	idPattern              = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	environmentNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

const (
	MaxReplicas = 1000
	MaxCPUCores = 1024
)

func ValidName(value string) bool {
	return namePattern.MatchString(value)
}

func ValidID(value string) bool {
	return idPattern.MatchString(value)
}

func (application *Application) Validate() error {
	var problems []error

	addProblem := func(format string, arguments ...any) {
		problems = append(problems, fmt.Errorf(format, arguments...))
	}

	if !ValidName(application.Name) {
		addProblem("name %q must be a lowercase DNS label (a-z, 0-9, '-', max. 63 characters)", application.Name)
	}

	if strings.TrimSpace(application.Version) == "" {
		addProblem("version is required")
	}

	if strings.TrimSpace(application.Command) == "" {
		addProblem("command is required")
	}

	if application.Replicas < 0 || application.Replicas > MaxReplicas {
		addProblem("replicas must be between 0 and %d", MaxReplicas)
	}

	for name := range application.Env {
		if !environmentNamePattern.MatchString(name) {
			addProblem("env: invalid variable name %q", name)
		}
	}

	cpuMillicores, err := application.Resources.CPU.Millicores()
	if err != nil {
		addProblem("resources.cpu: %v", err)
	} else if cpuMillicores > MaxCPUCores*1000 {
		addProblem("resources.cpu: at most %d cores", MaxCPUCores)
	}

	if application.Resources.MemoryMB < 0 {
		addProblem("resources.memory_mb must not be negative")
	}

	healthCheck := application.HealthCheck

	if healthCheck.Path != "" && !strings.HasPrefix(healthCheck.Path, "/") {
		addProblem("health_check.path must start with '/'")
	}

	if healthCheck.Port < 0 || healthCheck.Port > 65535 {
		addProblem("health_check.port must be between 0 and 65535")
	}

	if healthCheck.IntervalSeconds < 0 || healthCheck.IntervalSeconds > 3600 {
		addProblem("health_check.interval_seconds must be between 1 and 3600")
	}

	if healthCheck.Threshold < 0 || healthCheck.Threshold > 100 {
		addProblem("health_check.threshold must be between 1 and 100")
	}

	return errors.Join(problems...)
}
