package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const (
	envPrefix  = "ORCHESTRATOR_"
	envFileEnv = envPrefix + "ENV_FILE"

	annotationEnvFiles = "orchestrator/env-files"

	controllerEnvFile = "controller.env"
	agentEnvFile      = "agent.env"
)

var envFileDirs = []string{"/etc/orchestrator"}

type envReader struct {
	errors []error
}

func (reader *envReader) lookup(name string) (string, bool) {
	value, ok := os.LookupEnv(envPrefix + name)
	if !ok {
		reader.errors = append(reader.errors, fmt.Errorf("%s%s is not set", envPrefix, name))
	}

	return value, ok
}

func (reader *envReader) invalid(name, value string, err error) {
	reader.errors = append(reader.errors, fmt.Errorf("invalid %s%s=%q: %w", envPrefix, name, value, err))
}

func (reader *envReader) optionalString(name string) string {
	value, _ := reader.lookup(name)

	return value
}

func (reader *envReader) string(name string) string {
	value, ok := reader.lookup(name)
	if ok && value == "" {
		reader.errors = append(reader.errors, fmt.Errorf("%s%s is empty", envPrefix, name))
	}

	return value
}

func (reader *envReader) int(name string) int {
	value, ok := reader.lookup(name)
	if !ok {
		return 0
	}

	number, err := strconv.Atoi(value)
	if err != nil {
		reader.invalid(name, value, err)
	}

	return number
}

func (reader *envReader) bool(name string) bool {
	value, ok := reader.lookup(name)
	if !ok {
		return false
	}

	flag, err := strconv.ParseBool(value)
	if err != nil {
		reader.invalid(name, value, err)
	}

	return flag
}

func (reader *envReader) duration(name string) time.Duration {
	value, ok := reader.lookup(name)
	if !ok {
		return 0
	}

	duration, err := time.ParseDuration(value)
	if err == nil && duration <= 0 {
		err = errors.New("must be positive")
	}

	if err != nil {
		reader.invalid(name, value, err)
	}

	return duration
}

func (reader *envReader) err() error {
	return errors.Join(reader.errors...)
}

func loadEnvFile(command *cobra.Command, explicitFile string) error {
	if explicitFile == "" {
		explicitFile = os.Getenv(envFileEnv)
	}

	if explicitFile != "" {
		return readEnvFile(explicitFile)
	}

	for _, name := range defaultEnvFiles(command) {
		for _, directory := range envFileDirs {
			path := filepath.Join(directory, name)

			err := readEnvFile(path)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}

			return err
		}
	}

	return nil
}

func defaultEnvFiles(command *cobra.Command) []string {
	for current := command; current != nil; current = current.Parent() {
		if files, ok := current.Annotations[annotationEnvFiles]; ok {
			return strings.Split(files, ",")
		}
	}

	return nil
}

func readEnvFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	lineNumber := 0

	for scanner.Scan() {
		lineNumber++

		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		line = strings.TrimPrefix(line, "export ")

		key, value, found := strings.Cut(line, "=")
		key = strings.TrimSpace(key)

		if !found || key == "" || strings.ContainsAny(key, " \t") {
			return fmt.Errorf("%s:%d: expected KEY=VALUE", path, lineNumber)
		}

		value, err = parseEnvValue(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("%s:%d: %w", path, lineNumber, err)
		}

		if _, exists := os.LookupEnv(key); exists {
			continue
		}

		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("%s:%d: %w", path, lineNumber, err)
		}
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	return nil
}

func parseEnvValue(value string) (string, error) {
	if value == "" {
		return "", nil
	}

	if quote := value[0]; quote == '"' || quote == '\'' {
		end := strings.IndexByte(value[1:], quote)
		if end < 0 {
			return "", errors.New("unterminated quoted value")
		}

		rest := strings.TrimSpace(value[end+2:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return "", errors.New("unexpected text after quoted value")
		}

		return value[1 : end+1], nil
	}

	if index := strings.Index(value, " #"); index >= 0 {
		value = strings.TrimSpace(value[:index])
	}

	return value, nil
}
