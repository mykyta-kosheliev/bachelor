package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

func (agent *Agent) healthLoop(healthContext context.Context, instance *localInstance) {
	agent.mutex.Lock()
	healthCheck := instance.spec.HealthCheck
	address := fmt.Sprintf("http://127.0.0.1:%d%s", instance.port, healthCheck.Path)
	agent.mutex.Unlock()

	interval := time.Duration(healthCheck.IntervalSeconds) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}

	threshold := max(healthCheck.Threshold, 1)
	startupInterval := min(agent.config.StartupProbeInterval, interval)
	deadline := time.Now().Add(agent.config.StartupTimeout)

	timer := time.NewTimer(startupInterval)
	defer timer.Stop()

	healthy := false
	failures := 0

	for {
		select {
		case <-healthContext.Done():
			return
		case <-timer.C:
		}

		err := agent.check(healthContext, address)
		if healthContext.Err() != nil {
			return
		}

		if !healthy {
			if err == nil {
				healthy = true

				agent.markRunning(instance)
				timer.Reset(interval)

				continue
			}

			if time.Now().After(deadline) {
				agent.failInstance(instance, fmt.Sprintf("startup timeout: %v", err))

				return
			}

			timer.Reset(startupInterval)

			continue
		}

		if err == nil {
			failures = 0
		} else {
			failures++

			agent.logger.Debug("check failed", "instance", instance.id, "failures", failures, "err", err)

			if failures >= threshold {
				agent.failInstance(instance, fmt.Sprintf("health check failed %d times: %v", failures, err))

				return
			}
		}

		timer.Reset(interval)
	}
}

func (agent *Agent) check(checkContext context.Context, address string) error {
	request, err := http.NewRequestWithContext(checkContext, http.MethodGet, address, nil)
	if err != nil {
		return err
	}

	response, err := agent.probeClient.Do(request)
	if err != nil {
		return err
	}

	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	_ = response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}

	return nil
}
