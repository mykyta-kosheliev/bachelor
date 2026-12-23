package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"orchestrator/model"
)

type localInstance struct {
	id      string
	spec    model.LaunchSpec
	status  model.InstanceStatus
	message string

	processID int
	port      int
	startedAt time.Time

	command           *exec.Cmd
	done              chan struct{}
	exited            bool
	cgroupPath        string
	logFile           *os.File
	cancelHealthCheck context.CancelFunc

	stopRequested bool
}

func (instance *localInstance) report() model.InstanceReport {
	return model.InstanceReport{
		ID:          instance.id,
		Application: instance.spec.Application,
		Version:     instance.spec.Version,
		Status:      instance.status,
		PID:         instance.processID,
		Port:        instance.port,
		Message:     instance.message,
		StartedAt:   instance.startedAt,
	}
}

func setProcessGroup(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killGroup(process *os.Process, signal syscall.Signal) error {
	if err := syscall.Kill(-process.Pid, signal); err != nil {
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}

		return err
	}

	return nil
}

func (agent *Agent) start(id string, spec model.LaunchSpec) {
	if !model.ValidID(id) {
		agent.logger.Warn("invalid instance id", "instance", id)

		return
	}

	agent.mutex.Lock()

	if _, exists := agent.instances[id]; exists {
		agent.mutex.Unlock()

		return
	}

	instance := &localInstance{id: id, spec: spec, status: model.StatusPending}
	agent.instances[id] = instance

	agent.mutex.Unlock()

	if err := agent.launch(instance); err != nil {
		agent.logger.Warn("start failed", "instance", id, "err", err)

		agent.mutex.Lock()

		instance.exited = true

		if instance.stopRequested {
			instance.status = model.StatusStopped
		} else {
			instance.status = model.StatusFailed
			instance.message = "start failed: " + err.Error()
		}

		agent.mutex.Unlock()
	}

	agent.changed()
}

func (agent *Agent) launch(instance *localInstance) (err error) {
	spec := instance.spec

	var port int

	if spec.HealthCheck.Port > 0 {
		port, err = spec.HealthCheck.Port, agent.portPool.Reserve(spec.HealthCheck.Port)
	} else {
		port, err = agent.portPool.Allocate()
	}

	if err != nil {
		return err
	}

	var cgroupPath string
	var logFile *os.File

	defer func() {
		if err == nil {
			return
		}

		agent.cgroups.remove(cgroupPath)
		agent.portPool.Release(port)

		if logFile != nil {
			_ = logFile.Close()
		}
	}()

	if cgroupPath, err = agent.cgroups.create(instance.id, spec.CPUMillicores, spec.MemoryMB); err != nil {
		return fmt.Errorf("cgroup: %w", err)
	}

	logFile, err = os.OpenFile(filepath.Join(agent.config.LogDir, instance.id+".log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}

	command := exec.Command(spec.Command, spec.Args...)
	command.Dir = spec.WorkingDir
	command.Env = buildEnvironment(spec, instance.id, port)
	command.Stdout = logFile
	command.Stderr = logFile

	setProcessGroup(command)

	if err = command.Start(); err != nil {
		return err
	}

	processID := command.Process.Pid

	if err = agent.cgroups.addProcess(cgroupPath, processID); err != nil {
		_ = killGroup(command.Process, syscall.SIGKILL)
		_ = command.Wait()

		return fmt.Errorf("cgroup: %w", err)
	}

	healthContext, cancel := context.WithCancel(context.Background())

	agent.mutex.Lock()

	instance.command = command
	instance.processID = processID
	instance.port = port
	instance.startedAt = time.Now()
	instance.cgroupPath = cgroupPath
	instance.logFile = logFile
	instance.done = make(chan struct{})
	instance.cancelHealthCheck = cancel

	stopNow := instance.stopRequested
	if !stopNow {
		instance.status = model.StatusPending
	}

	agent.mutex.Unlock()

	agent.logger.Info("started", "instance", instance.id, "pid", processID, "port", port)

	go agent.wait(instance)

	switch {
	case stopNow:
		go agent.terminate(instance)
	case spec.HealthCheck.Path == "":
		agent.markRunning(instance)
	default:
		go agent.healthLoop(healthContext, instance)
	}

	return nil
}

func buildEnvironment(spec model.LaunchSpec, id string, port int) []string {
	environment := make([]string, 0, len(os.Environ())+len(spec.Env)+3)

	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")

		if strings.HasPrefix(name, "ORCHESTRATOR_") || name == "PORT" {
			continue
		}

		if _, overridden := spec.Env[name]; overridden {
			continue
		}

		environment = append(environment, entry)
	}

	for name, value := range spec.Env {
		if name == "PORT" {
			continue
		}

		environment = append(environment, name+"="+value)
	}

	return append(environment,
		"PORT="+strconv.Itoa(port),
		"ORCHESTRATOR_INSTANCE_ID="+id,
		"ORCHESTRATOR_APP="+spec.Application,
	)
}

func (agent *Agent) wait(instance *localInstance) {
	waitErr := instance.command.Wait()

	agent.mutex.Lock()

	instance.exited = true
	instance.cancelHealthCheck()
	close(instance.done)

	switch {
	case instance.status == model.StatusFailed:
	case instance.stopRequested:
		instance.status = model.StatusStopped
	default:
		instance.status = model.StatusFailed
		instance.message = "exited: " + describeExit(instance.command.ProcessState, waitErr)
	}

	status, message := instance.status, instance.message
	cgroupPath, port, logFile := instance.cgroupPath, instance.port, instance.logFile

	instance.processID = 0

	agent.mutex.Unlock()

	agent.logger.Info("exited", "instance", instance.id, "status", status, "message", message)
	agent.changed()

	agent.cgroups.remove(cgroupPath)
	agent.portPool.Release(port)

	_ = logFile.Close()
}

func describeExit(processState *os.ProcessState, waitErr error) string {
	if processState == nil {
		if waitErr != nil {
			return waitErr.Error()
		}

		return "unknown"
	}

	if waitStatus, isWaitStatus := processState.Sys().(syscall.WaitStatus); isWaitStatus && waitStatus.Signaled() {
		return "signal " + waitStatus.Signal().String()
	}

	return "code " + strconv.Itoa(processState.ExitCode())
}

func (agent *Agent) stop(id string) {
	agent.mutex.Lock()

	instance, exists := agent.instances[id]
	if !exists {
		if model.ValidID(id) {
			agent.instances[id] = &localInstance{
				id:      id,
				status:  model.StatusStopped,
				exited:  true,
				message: "not found",
			}
		}

		agent.mutex.Unlock()
		agent.changed()

		return
	}

	if instance.exited || instance.stopRequested {
		agent.mutex.Unlock()

		return
	}

	instance.stopRequested = true

	if instance.status != model.StatusFailed {
		instance.status = model.StatusStopping
	}

	if instance.cancelHealthCheck != nil {
		instance.cancelHealthCheck()
	}

	launched := instance.command != nil

	agent.mutex.Unlock()
	agent.changed()

	if launched {
		go agent.terminate(instance)
	}
}

func (agent *Agent) terminate(instance *localInstance) {
	agent.mutex.Lock()
	command, done := instance.command, instance.done
	agent.mutex.Unlock()

	if command == nil || done == nil {
		return
	}

	select {
	case <-done:
		return
	default:
	}

	if err := killGroup(command.Process, syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		agent.logger.Debug("sigterm failed", "instance", instance.id, "err", err)
	}

	timer := time.NewTimer(agent.config.StopTimeout)
	defer timer.Stop()

	select {
	case <-done:
	case <-timer.C:
		agent.logger.Warn("sigkill", "instance", instance.id)

		_ = killGroup(command.Process, syscall.SIGKILL)
	}
}

func (agent *Agent) waitExit(instance *localInstance, timeout time.Duration) {
	agent.mutex.Lock()
	done := instance.done
	agent.mutex.Unlock()

	if done == nil {
		return
	}

	select {
	case <-done:
	case <-time.After(timeout):
	}
}

func (agent *Agent) markRunning(instance *localInstance) {
	agent.mutex.Lock()

	transitioned := instance.status == model.StatusPending && !instance.exited && !instance.stopRequested
	if transitioned {
		instance.status = model.StatusRunning
	}

	agent.mutex.Unlock()

	if !transitioned {
		return
	}

	agent.logger.Info("healthy", "instance", instance.id, "after", time.Since(instance.startedAt).Round(time.Millisecond))
	agent.changed()
}

func (agent *Agent) failInstance(instance *localInstance, reason string) {
	agent.mutex.Lock()

	if instance.exited || instance.stopRequested || instance.status == model.StatusFailed {
		agent.mutex.Unlock()

		return
	}

	instance.status = model.StatusFailed
	instance.message = reason

	agent.mutex.Unlock()

	agent.logger.Warn("failed", "instance", instance.id, "reason", reason)
	agent.changed()

	agent.terminate(instance)
}
