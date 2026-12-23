package controller

import "time"

type backoffState struct {
	failures    int
	lastFailure time.Time
	notBefore   time.Time
}

func (controller *Controller) backoffDelay(failures int) time.Duration {
	if failures <= 1 {
		return 0
	}

	delay := controller.config.BackoffBase

	for attempt := 2; attempt < failures; attempt++ {
		delay *= 2

		if delay >= controller.config.BackoffMax {
			return controller.config.BackoffMax
		}
	}

	return min(delay, controller.config.BackoffMax)
}

func (controller *Controller) recordFailure(applicationName string, now time.Time) {
	backoff := controller.backoffs[applicationName]
	if backoff == nil {
		backoff = &backoffState{}
		controller.backoffs[applicationName] = backoff
	}

	backoff.failures++
	backoff.lastFailure = now
	backoff.notBefore = now.Add(controller.backoffDelay(backoff.failures))

	if delay := backoff.notBefore.Sub(now); delay > 0 {
		controller.logger.Info("backoff", "application", applicationName, "failures", backoff.failures, "delay", delay)
	}
}

func (controller *Controller) resetBackoff(applicationName string, ready, active int, now time.Time) {
	backoff := controller.backoffs[applicationName]
	if backoff == nil {
		return
	}

	desired := controller.applications[applicationName].Replicas

	if ready >= desired && active == ready && now.Sub(backoff.lastFailure) >= controller.config.BackoffReset {
		delete(controller.backoffs, applicationName)
	}
}
