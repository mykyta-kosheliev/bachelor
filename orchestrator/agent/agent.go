package agent

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"orchestrator/model"
)

type Config struct {
	ControllerURL        string
	NodeID               string
	Token                string
	Address              string
	StartPort            int
	CgroupRoot           string
	DisableCgroups       bool
	LogDir               string
	StopTimeout          time.Duration
	HeartbeatInterval    time.Duration
	StartupProbeInterval time.Duration
	StartupTimeout       time.Duration
	ProbeTimeout         time.Duration
	Logger               *slog.Logger
}

func (config *Config) validate() error {
	if config.LogDir == "" || (config.CgroupRoot == "" && !config.DisableCgroups) {
		return errors.New("log directory and cgroup root are required")
	}

	if config.StopTimeout <= 0 || config.HeartbeatInterval <= 0 || config.StartupProbeInterval <= 0 || config.StartupTimeout <= 0 {
		return errors.New("stop timeout, heartbeat interval, startup probe interval and startup timeout must be positive")
	}

	return nil
}

func (config *Config) setDefaults() {
	if config.ProbeTimeout <= 0 {
		config.ProbeTimeout = time.Second
	}

	if config.Logger == nil {
		config.Logger = slog.Default()
	}
}

type Agent struct {
	config      Config
	logger      *slog.Logger
	baseURL     *url.URL
	client      *http.Client
	probeClient *http.Client
	portPool    *PortPool
	cgroups     *cgroupManager
	session     string

	notify chan struct{}

	mutex     sync.Mutex
	sequence  uint64
	instances map[string]*localInstance
}

var errUnknownNode = errors.New("node not registered at controller")

func New(config Config) (*Agent, error) {
	if err := config.validate(); err != nil {
		return nil, err
	}

	config.setDefaults()

	if !model.ValidID(config.NodeID) {
		return nil, fmt.Errorf("invalid node id %q", config.NodeID)
	}

	if config.Token == "" {
		return nil, errors.New("a token is required")
	}

	baseURL, err := url.Parse(strings.TrimRight(config.ControllerURL, "/"))
	if err != nil || baseURL.Scheme == "" || baseURL.Host == "" {
		return nil, fmt.Errorf("invalid controller URL %q", config.ControllerURL)
	}

	portPool, err := NewPortPool(config.StartPort, config.StartPort+portPoolSize)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(config.LogDir, 0o750); err != nil {
		return nil, fmt.Errorf("create log directory: %w", err)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 4

	probeTransport := http.DefaultTransport.(*http.Transport).Clone()
	probeTransport.Proxy = nil
	probeTransport.MaxIdleConnsPerHost = 2

	sessionBytes := make([]byte, 8)
	_, _ = rand.Read(sessionBytes)

	return &Agent{
		config:      config,
		logger:      config.Logger,
		baseURL:     baseURL,
		client:      &http.Client{Transport: transport, Timeout: 90 * time.Second},
		probeClient: &http.Client{Transport: probeTransport, Timeout: config.ProbeTimeout},
		portPool:    portPool,
		session:     hex.EncodeToString(sessionBytes),
		notify:      make(chan struct{}, 1),
		instances:   map[string]*localInstance{},
	}, nil
}

func (agent *Agent) Run(runContext context.Context) error {
	agent.cgroups = newCgroupManager(agent.config.CgroupRoot, !agent.config.DisableCgroups, agent.logger)

	if err := agent.register(runContext); err != nil {
		return err
	}

	var waitGroup sync.WaitGroup

	waitGroup.Go(func() { agent.reportLoop(runContext) })
	agent.pollLoop(runContext)
	waitGroup.Wait()

	agent.shutdown()

	return nil
}

func (agent *Agent) register(runContext context.Context) error {
	delay := time.Second

	for {
		address := cmp.Or(agent.config.Address, agent.detectAddress())
		request := model.RegisterRequest{Address: address, Session: agent.session, Capacity: hostCapacity()}

		err := agent.call(runContext, http.MethodPost, "/nodes/"+agent.config.NodeID+"/register", request, nil)
		if err == nil {
			agent.logger.Info("registered", "node", agent.config.NodeID, "address", address)

			return nil
		}

		var responseError *statusError
		if errors.As(err, &responseError) && responseError.status == http.StatusUnauthorized {
			return fmt.Errorf("registration rejected: %w", err)
		}

		agent.logger.Warn("register failed", "err", err, "retry", delay)

		if !sleep(runContext, delay) {
			return runContext.Err()
		}

		delay = min(delay*2, 10*time.Second)
	}
}

func (agent *Agent) pollLoop(runContext context.Context) {
	delay := time.Second

	for runContext.Err() == nil {
		response, err := agent.poll(runContext, true)
		if err != nil {
			if runContext.Err() != nil {
				return
			}

			if errors.Is(err, errUnknownNode) {
				agent.logger.Warn("node unknown, registering again")

				if agent.register(runContext) != nil {
					return
				}

				continue
			}

			agent.logger.Warn("poll failed", "err", err, "retry", delay)

			if !sleep(runContext, delay) {
				return
			}

			delay = min(delay*2, 10*time.Second)

			continue
		}

		delay = time.Second

		agent.execute(response.Commands)
	}
}

func (agent *Agent) reportLoop(runContext context.Context) {
	ticker := time.NewTicker(agent.config.HeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-runContext.Done():
			return
		case <-ticker.C:
		case <-agent.notify:
		}

		response, err := agent.poll(runContext, false)
		if err != nil {
			if runContext.Err() == nil && !errors.Is(err, errUnknownNode) {
				agent.logger.Debug("report failed", "err", err)
			}

			continue
		}

		agent.execute(response.Commands)
	}
}

func (agent *Agent) poll(pollContext context.Context, wait bool) (model.PollResponse, error) {
	request, delivered := agent.snapshot()

	var response model.PollResponse

	path := "/nodes/" + agent.config.NodeID + "/poll"
	if !wait {
		path += "?wait=false"
	}

	if err := agent.call(pollContext, http.MethodPost, path, request, &response); err != nil {
		return response, err
	}

	agent.forget(delivered)

	return response, nil
}

func (agent *Agent) execute(commands []model.Command) {
	for _, command := range commands {
		switch command.Type {
		case model.CommandStart:
			if command.Spec == nil {
				agent.logger.Warn("start without spec", "instance", command.InstanceID)

				continue
			}

			go agent.start(command.InstanceID, *command.Spec)

		case model.CommandStop:
			agent.stop(command.InstanceID)

		default:
			agent.logger.Warn("unknown command", "type", command.Type)
		}
	}
}

func (agent *Agent) changed() {
	select {
	case agent.notify <- struct{}{}:
	default:
	}
}

func (agent *Agent) snapshot() (model.PollRequest, []string) {
	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	agent.sequence++

	request := model.PollRequest{
		Session:   agent.session,
		Sequence:  agent.sequence,
		Instances: make([]model.InstanceReport, 0, len(agent.instances)),
	}

	var delivered []string

	for _, instance := range agent.instances {
		request.Instances = append(request.Instances, instance.report())

		if instance.exited && instance.status.Terminal() {
			delivered = append(delivered, instance.id)
		}
	}

	slices.SortFunc(request.Instances, func(left, right model.InstanceReport) int {
		return cmp.Compare(left.ID, right.ID)
	})

	return request, delivered
}

func (agent *Agent) forget(ids []string) {
	if len(ids) == 0 {
		return
	}

	agent.mutex.Lock()
	defer agent.mutex.Unlock()

	for _, id := range ids {
		if instance, exists := agent.instances[id]; exists && instance.exited && instance.status.Terminal() {
			delete(agent.instances, id)
		}
	}
}

func (agent *Agent) shutdown() {
	agent.mutex.Lock()

	var running []*localInstance

	for _, instance := range agent.instances {
		if !instance.exited {
			running = append(running, instance)
		}
	}

	agent.mutex.Unlock()

	if len(running) > 0 {
		agent.logger.Info("stopping instances", "count", len(running))
	}

	var waitGroup sync.WaitGroup

	for _, instance := range running {
		waitGroup.Go(func() {
			agent.stop(instance.id)
			agent.waitExit(instance, agent.config.StopTimeout+2*time.Second)
		})
	}

	waitGroup.Wait()

	finalContext, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if _, err := agent.poll(finalContext, false); err != nil {
		agent.logger.Debug("final report failed", "err", err)
	}
}

type statusError struct {
	status   int
	response model.ErrorResponse
}

func (statusErr *statusError) Error() string {
	return fmt.Sprintf("controller returned %d: %s", statusErr.status, statusErr.response.Error)
}

func (agent *Agent) call(callContext context.Context, method, path string, input, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}

	request, err := http.NewRequestWithContext(callContext, method, agent.baseURL.String()+path, bytes.NewReader(body))
	if err != nil {
		return err
	}

	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+agent.config.Token)

	response, err := agent.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if response.StatusCode/100 != 2 {
		responseError := &statusError{status: response.StatusCode}
		_ = json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&responseError.response)

		if response.StatusCode == http.StatusNotFound && responseError.response.Code == model.ErrCodeUnknownNode {
			return errUnknownNode
		}

		return responseError
	}

	if output == nil {
		_, _ = io.Copy(io.Discard, response.Body)

		return nil
	}

	return json.NewDecoder(response.Body).Decode(output)
}

func (agent *Agent) detectAddress() string {
	host := agent.baseURL.Hostname()

	port := agent.baseURL.Port()
	if port == "" {
		port = "80"
	}

	connection, err := net.Dial("udp", net.JoinHostPort(host, port))
	if err != nil {
		hostname, _ := os.Hostname()

		return hostname
	}
	defer connection.Close()

	return connection.LocalAddr().(*net.UDPAddr).IP.String()
}

func hostCapacity() model.Capacity {
	return model.Capacity{CPUCores: float64(runtime.NumCPU()), MemoryMB: totalMemoryMB()}
}

func totalMemoryMB() int {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}

	for line := range strings.Lines(string(data)) {
		rest, found := strings.CutPrefix(line, "MemTotal:")
		if !found {
			continue
		}

		kilobytes, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(rest), " kB"))
		if err != nil {
			return 0
		}

		return kilobytes / 1024
	}

	return 0
}

func sleep(sleepContext context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()

	select {
	case <-sleepContext.Done():
		return false
	case <-timer.C:
		return true
	}
}
