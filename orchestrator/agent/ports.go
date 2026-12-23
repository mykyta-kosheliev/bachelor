package agent

import (
	"fmt"
	"net"
	"strconv"
	"sync"
)

const portPoolSize = 100

type PortPool struct {
	mutex     sync.Mutex
	firstPort int
	lastPort  int
	nextPort  int
	usedPorts map[int]bool
}

func NewPortPool(firstPort, lastPort int) (*PortPool, error) {
	if firstPort < 1 || lastPort > 65535 || firstPort > lastPort {
		return nil, fmt.Errorf("invalid port range %d-%d", firstPort, lastPort)
	}

	return &PortPool{
		firstPort: firstPort,
		lastPort:  lastPort,
		nextPort:  firstPort,
		usedPorts: map[int]bool{},
	}, nil
}

func (pool *PortPool) Allocate() (int, error) {
	pool.mutex.Lock()
	defer pool.mutex.Unlock()

	size := pool.lastPort - pool.firstPort + 1

	for offset := range size {
		port := pool.firstPort + (pool.nextPort-pool.firstPort+offset)%size

		if pool.usedPorts[port] || !canBind(port) {
			continue
		}

		pool.usedPorts[port] = true
		pool.nextPort = port + 1

		if pool.nextPort > pool.lastPort {
			pool.nextPort = pool.firstPort
		}

		return port, nil
	}

	return 0, fmt.Errorf("no free port in range %d-%d", pool.firstPort, pool.lastPort)
}

func (pool *PortPool) Reserve(port int) error {
	pool.mutex.Lock()
	defer pool.mutex.Unlock()

	if pool.usedPorts[port] {
		return fmt.Errorf("port %d already assigned", port)
	}

	if !canBind(port) {
		return fmt.Errorf("port %d in use", port)
	}

	pool.usedPorts[port] = true

	return nil
}

func (pool *PortPool) Release(port int) {
	if port == 0 {
		return
	}

	pool.mutex.Lock()
	delete(pool.usedPorts, port)
	pool.mutex.Unlock()
}

func canBind(port int) bool {
	listener, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return false
	}

	_ = listener.Close()

	return true
}
