package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	cgroupMount = "/sys/fs/cgroup"
	cpuPeriodUS = 100000
)

type cgroupManager struct {
	root    string
	enabled bool
	logger  *slog.Logger
}

func newCgroupManager(root string, enabled bool, logger *slog.Logger) *cgroupManager {
	manager := &cgroupManager{root: root, logger: logger}

	if !enabled {
		logger.Info("cgroups disabled")

		return manager
	}

	if _, err := os.Stat(filepath.Join(cgroupMount, "cgroup.controllers")); err != nil {
		logger.Warn("cgroups v2 unavailable, limits disabled", "err", err)

		return manager
	}

	if err := os.MkdirAll(root, 0o755); err != nil {
		logger.Warn("cgroup root failed, limits disabled", "root", root, "err", err)

		return manager
	}

	var parents []string

	for directory := filepath.Dir(root); strings.HasPrefix(directory, cgroupMount); directory = filepath.Dir(directory) {
		parents = append(parents, directory)

		if directory == cgroupMount {
			break
		}
	}

	for index := len(parents) - 1; index >= 0; index-- {
		_ = enableControllers(parents[index])
	}

	if err := enableControllers(root); err != nil {
		logger.Warn("cgroup controllers failed, limits disabled", "root", root, "err", err)

		return manager
	}

	manager.enabled = true
	manager.cleanupOrphans()

	logger.Info("cgroups enabled", "root", root)

	return manager
}

func enableControllers(directory string) error {
	return os.WriteFile(filepath.Join(directory, "cgroup.subtree_control"), []byte("+cpu +memory"), 0)
}

func (manager *cgroupManager) cleanupOrphans() {
	entries, err := os.ReadDir(manager.root)
	if err != nil {
		return
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		manager.logger.Warn("removing stale cgroup", "cgroup", entry.Name())
		manager.remove(filepath.Join(manager.root, entry.Name()))
	}
}

func (manager *cgroupManager) create(id string, cpuMillicores int64, memoryMB int) (string, error) {
	if !manager.enabled {
		return "", nil
	}

	path := filepath.Join(manager.root, id)

	if _, err := os.Stat(path); err == nil {
		manager.remove(path)
	}

	if err := os.Mkdir(path, 0o755); err != nil {
		return "", err
	}

	if memoryMB > 0 {
		limit := strconv.FormatInt(int64(memoryMB)*1024*1024, 10)

		if err := writeFile(path, "memory.max", limit); err != nil {
			manager.remove(path)

			return "", err
		}

		_ = writeFile(path, "memory.swap.max", "0")
	}

	if cpuMillicores > 0 {
		quota := max(cpuMillicores*cpuPeriodUS/1000, 1000)

		if err := writeFile(path, "cpu.max", fmt.Sprintf("%d %d", quota, cpuPeriodUS)); err != nil {
			manager.remove(path)

			return "", err
		}
	}

	return path, nil
}

func (manager *cgroupManager) addProcess(path string, processID int) error {
	if path == "" {
		return nil
	}

	return writeFile(path, "cgroup.procs", strconv.Itoa(processID))
}

func (manager *cgroupManager) remove(path string) {
	if path == "" {
		return
	}

	_ = writeFile(path, "cgroup.kill", "1")

	for range 50 {
		err := os.Remove(path)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return
		}

		if !errors.Is(err, syscall.EBUSY) {
			manager.logger.Warn("cgroup remove failed", "cgroup", path, "err", err)

			return
		}

		time.Sleep(20 * time.Millisecond)
	}

	manager.logger.Warn("cgroup busy", "cgroup", path)
}

func writeFile(directory, name, value string) error {
	if err := os.WriteFile(filepath.Join(directory, name), []byte(value), 0); err != nil {
		return fmt.Errorf("write %s=%s: %w", name, strings.TrimSpace(value), err)
	}

	return nil
}
